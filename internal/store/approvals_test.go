package store

import (
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// mustBegin starts a tx against s and registers a rollback cleanup, matching
// the pattern the other tx-scoped function tests in this package use.
func mustBegin(t *testing.T, s *Store) *sql.Tx {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func TestInsertAwaitingApprovalIsIdempotent(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	for range 2 { // second insert must be a silent no-op
		if _, err := InsertAwaitingApproval(tx, now,
			"pr", "acme/site#7", "abc123", "", nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	a, err := OpenApprovalForLane(tx, "pr", "acme/site#7", "")
	if err != nil {
		t.Fatal(err)
	}
	if a.State != "awaiting" || a.SubjectRevision != "abc123" {
		t.Errorf("got state %q revision %q", a.State, a.SubjectRevision)
	}

	var count int
	if err := tx.QueryRow(
		`SELECT count(*) FROM approvals WHERE entity_kind = 'pr' AND entity_id = 'acme/site#7'`,
	).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("got %d rows, want 1 (second insert must not duplicate)", count)
	}
}

func TestApprovalResolveApprovedClosesOpenLookup(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	if _, err := InsertAwaitingApproval(tx, now,
		"pr", "acme/site#8", "sha1", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	a, err := OpenApprovalForLane(tx, "pr", "acme/site#8", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := ResolveApproval(tx, a.ID, "approved", nil, now); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenApprovalForLane(tx, "pr", "acme/site#8", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("got err %v, want ErrNotFound", err)
	}
}

func TestApprovalResolveChangesRequestedStaysOpen(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	if _, err := InsertAwaitingApproval(tx, now,
		"pr", "acme/site#9", "sha1", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	a, err := OpenApprovalForLane(tx, "pr", "acme/site#9", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := ResolveApproval(tx, a.ID, "changes_requested", nil, now); err != nil {
		t.Fatal(err)
	}
	got, err := OpenApprovalForLane(tx, "pr", "acme/site#9", "")
	if err != nil {
		t.Fatalf("still-open lookup: %v", err)
	}
	if got.State != "changes_requested" {
		t.Errorf("got state %q, want changes_requested", got.State)
	}
}

func TestReopenApprovalClearsResolutionAndNoOpsOnApproved(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	if err := s.CreateActor(t.Context(), "reviewer-1", "human", "Reviewer", false); err != nil {
		t.Fatal(err)
	}
	reviewer := "reviewer-1"

	if _, err := InsertAwaitingApproval(tx, now,
		"pr", "acme/site#10", "sha1", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	a, err := OpenApprovalForLane(tx, "pr", "acme/site#10", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := ResolveApproval(tx, a.ID, "changes_requested", &reviewer, now); err != nil {
		t.Fatal(err)
	}
	resolved, err := OpenApprovalForLane(tx, "pr", "acme/site#10", "")
	if err != nil {
		t.Fatal(err)
	}
	if resolved.ResolvingActor == nil || *resolved.ResolvingActor != reviewer || resolved.ResolvedAt == nil {
		t.Fatalf("got resolvingActor %v resolvedAt %v, want %q/non-nil (ResolveApproval must stamp both)",
			resolved.ResolvingActor, resolved.ResolvedAt, reviewer)
	}
	if err := ReopenApproval(tx, a.ID); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenApprovalForLane(tx, "pr", "acme/site#10", "")
	if err != nil {
		t.Fatal(err)
	}
	if reopened.State != "awaiting" || reopened.ResolvingActor != nil || reopened.ResolvedAt != nil {
		t.Errorf("got state %q resolvingActor %v resolvedAt %v, want awaiting/nil/nil",
			reopened.State, reopened.ResolvingActor, reopened.ResolvedAt)
	}

	// Approved is not reopenable: ReopenApproval must leave it untouched.
	if err := ResolveApproval(tx, a.ID, "approved", &reviewer, now); err != nil {
		t.Fatal(err)
	}
	if err := ReopenApproval(tx, a.ID); err != nil {
		t.Fatal(err)
	}
	var stillState string
	if err := tx.QueryRow(`SELECT state FROM approvals WHERE id = $1`, a.ID).Scan(&stillState); err != nil {
		t.Fatal(err)
	}
	if stillState != "approved" {
		t.Errorf("got state %q, want approved (no-op)", stillState)
	}
}

func TestGetApproval(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	now := time.Now().UTC()

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InsertAwaitingApproval(tx, now,
		"pr", "acme/site#11", "sha1", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	a, err := OpenApprovalForLane(tx, "pr", "acme/site#11", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	got, err := s.GetApproval(t.Context(), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.EntityID != "acme/site#11" || got.State != "awaiting" {
		t.Errorf("got entityID %q state %q", got.EntityID, got.State)
	}

	if _, err := s.GetApproval(t.Context(), a.ID+1_000_000); !errors.Is(err, ErrNotFound) {
		t.Errorf("got err %v, want ErrNotFound", err)
	}
}

func TestSetRequiredActor(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	if err := s.CreateActor(t.Context(), "actor-a", "human", "A", false); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateActor(t.Context(), "actor-b", "human", "B", false); err != nil {
		t.Fatal(err)
	}

	if _, err := InsertAwaitingApproval(tx, now,
		"pr", "acme/site#12", "sha1", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	a, err := OpenApprovalForLane(tx, "pr", "acme/site#12", "")
	if err != nil {
		t.Fatal(err)
	}

	// required_actor starts NULL: fills.
	if err := SetRequiredActor(tx, a.ID, "actor-a"); err != nil {
		t.Fatal(err)
	}
	got, err := OpenApprovalForLane(tx, "pr", "acme/site#12", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.RequiredActor == nil || *got.RequiredActor != "actor-a" {
		t.Fatalf("got requiredActor %v, want actor-a", got.RequiredActor)
	}

	// Already set: must not overwrite.
	if err := SetRequiredActor(tx, a.ID, "actor-b"); err != nil {
		t.Fatal(err)
	}
	got2, err := OpenApprovalForLane(tx, "pr", "acme/site#12", "")
	if err != nil {
		t.Fatal(err)
	}
	if got2.RequiredActor == nil || *got2.RequiredActor != "actor-a" {
		t.Errorf("got requiredActor %v, want unchanged actor-a", got2.RequiredActor)
	}
}

func TestActorIDForGitHubLogin(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	if err := s.UpsertHumanActor(t.Context(), "octo-1", "Octocat", false, "Octocat", "", nil); err != nil {
		t.Fatal(err)
	}
	tx := mustBegin(t, s)

	got, err := ActorIDForGitHubLogin(tx, "octocat")
	if err != nil {
		t.Fatal(err)
	}
	if got != "octo-1" {
		t.Errorf("got %q, want octo-1 (case-insensitive match)", got)
	}

	miss, err := ActorIDForGitHubLogin(tx, "nobody")
	if err != nil {
		t.Fatal(err)
	}
	if miss != "" {
		t.Errorf("got %q, want empty string for unknown login", miss)
	}
}

func TestPREntityID(t *testing.T) {
	t.Parallel()
	got := PREntityID("sunstoneinstitute/worklode", 41)
	want := "sunstoneinstitute/worklode#41"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestApprovalsAwaiting(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t) // project "horndb" (key HDB), actor "stig"
	ctx := t.Context()
	if err := s.CreateProject(ctx, "acme", "Acme", "ACM"); err != nil {
		t.Fatal(err)
	}

	taskH := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "horndb", Title: "h", Body: "b", Priority: "medium",
		Kind: "feature", CreatedBy: "stig",
	})
	taskA := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "acme", Title: "a", Body: "b", Priority: "medium",
		Kind: "feature", CreatedBy: "stig",
	})

	prH := PullRequest{
		Repo: "sunstoneinstitute/h", Number: 1, Title: "h pr", State: "open",
		HeadRef: taskH.ID + "-fix", HeadSHA: "sha1",
		URL: "https://github.com/sunstoneinstitute/h/pull/1", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, prH, ""); err != nil {
		t.Fatal(err)
	}
	prA := PullRequest{
		Repo: "sunstoneinstitute/a", Number: 1, Title: "a pr", State: "open",
		HeadRef: taskA.ID + "-fix", HeadSHA: "sha2",
		URL: "https://github.com/sunstoneinstitute/a/pull/1", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, prA, ""); err != nil {
		t.Fatal(err)
	}
	prNobody := PullRequest{
		Repo: "sunstoneinstitute/h", Number: 2, Title: "nobody pr", State: "open",
		HeadRef: taskH.ID + "-nobody", HeadSHA: "sha3",
		URL: "https://github.com/sunstoneinstitute/h/pull/2", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, prNobody, ""); err != nil {
		t.Fatal(err)
	}

	role := "science-leads"
	actorStig := "stig"
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InsertAwaitingApproval(tx, taskTestNow, "pr",
		PREntityID(prH.Repo, prH.Number), "sha1", "", nil, &actorStig, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := InsertAwaitingApproval(tx, taskTestNow, "pr",
		PREntityID(prA.Repo, prA.Number), "sha2", "", &role, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := InsertAwaitingApproval(tx, taskTestNow, "pr",
		PREntityID(prNobody.Repo, prNobody.Number), "sha3", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Named actor and named group both count: 2 total, one per project.
	got, err := s.ApprovalsAwaiting(ctx, "stig", []string{"science-leads"})
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	byProject := map[string]int{}
	for _, c := range got {
		total += c.Count
		byProject[c.ProjectID] = c.Count
	}
	if total != 2 {
		t.Fatalf("got total %d, want 2: %+v", total, got)
	}
	if byProject["horndb"] != 1 || byProject["acme"] != 1 {
		t.Errorf("got counts %+v, want horndb=1 acme=1", byProject)
	}

	// Actor only, no groups: only the named-actor row counts.
	got, err = s.ApprovalsAwaiting(ctx, "stig", nil)
	if err != nil {
		t.Fatal(err)
	}
	total = 0
	for _, c := range got {
		total += c.Count
	}
	if total != 1 {
		t.Fatalf("got total %d, want 1: %+v", total, got)
	}

	// What is still open in a closed project is counted no more than it is
	// listed: nobody can decide it.
	if _, err := s.db.Exec(`UPDATE projects SET closed_at = now(), closed_by = 'stig' WHERE id = 'acme'`); err != nil {
		t.Fatal(err)
	}
	got, err = s.ApprovalsAwaiting(ctx, "stig", []string{"science-leads"})
	if err != nil || len(got) != 1 || got[0].ProjectID != "horndb" {
		t.Errorf("counts once acme is closed = %+v, %v, want horndb alone", got, err)
	}
	queue, err := s.ListAwaitingApprovals(ctx)
	if err != nil || slices.ContainsFunc(queue, func(a AwaitingApproval) bool { return a.Project == "acme" }) {
		t.Errorf("queue once acme is closed = %+v, %v", queue, err)
	}

	// The open-instance subject (no actor, no groups) matches nothing.
	got, err = s.ApprovalsAwaiting(ctx, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("got %+v, want no rows for actorID=\"\" and no groups", got)
	}
}

func TestListAwaitingApprovals(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()
	task := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "horndb", Title: "t", Body: "b", Priority: "medium",
		Kind: "feature", CreatedBy: "stig",
	})

	prOld := PullRequest{
		Repo: "sunstoneinstitute/q", Number: 1, Title: "old pr", State: "open",
		HeadRef: task.ID + "-old", HeadSHA: "sha-old",
		URL: "https://github.com/sunstoneinstitute/q/pull/1", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, prOld, ""); err != nil {
		t.Fatal(err)
	}
	prNew := PullRequest{
		Repo: "sunstoneinstitute/q", Number: 2, Title: "new pr", State: "open",
		HeadRef: task.ID + "-new", HeadSHA: "sha-new",
		URL: "https://github.com/sunstoneinstitute/q/pull/2", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, prNew, ""); err != nil {
		t.Fatal(err)
	}
	prResolved := PullRequest{
		Repo: "sunstoneinstitute/q", Number: 3, Title: "resolved pr", State: "open",
		HeadRef: task.ID + "-resolved", HeadSHA: "sha-resolved",
		URL: "https://github.com/sunstoneinstitute/q/pull/3", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, prResolved, ""); err != nil {
		t.Fatal(err)
	}

	older := taskTestNow.Add(-2 * time.Hour)
	newer := taskTestNow.Add(-1 * time.Hour)
	actorStig := "stig"

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InsertAwaitingApproval(tx, newer, "pr",
		PREntityID(prNew.Repo, prNew.Number), "sha-new", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := InsertAwaitingApproval(tx, older, "pr",
		PREntityID(prOld.Repo, prOld.Number), "sha-old", "", nil, &actorStig, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := InsertAwaitingApproval(tx, older.Add(-time.Hour), "pr",
		PREntityID(prResolved.Repo, prResolved.Number), "sha-resolved", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	resolved, err := OpenApprovalForLane(tx, "pr", PREntityID(prResolved.Repo, prResolved.Number), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := ResolveApproval(tx, resolved.ID, "approved", nil, taskTestNow); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	got, err := s.ListAwaitingApprovals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d rows, want 2 (resolved row must be excluded): %+v", len(got), got)
	}
	if got[0].Title != "old pr" || got[1].Title != "new pr" {
		t.Errorf("got order %q, %q; want oldest first: old pr, new pr",
			got[0].Title, got[1].Title)
	}

	// Assert the rest of the SELECT list too: title/url/author,
	// task/project, and required-actor columns are same-typed strings, so a
	// transposition in the SELECT or scan would pass silently if only
	// Title were checked.
	oldRow := got[0]
	if oldRow.Task != task.ID {
		t.Errorf("got TaskID %q, want %q", oldRow.Task, task.ID)
	}
	if oldRow.Project != "horndb" {
		t.Errorf("got ProjectID %q, want horndb", oldRow.Project)
	}
	if oldRow.ProjectName != "HornDB" {
		t.Errorf("got ProjectName %q, want HornDB", oldRow.ProjectName)
	}
	if oldRow.URL != prOld.URL {
		t.Errorf("got URL %q, want %q", oldRow.URL, prOld.URL)
	}
	if oldRow.RequiredActorName == nil || *oldRow.RequiredActorName != "Stig" {
		t.Errorf("got RequiredActorName %v, want Stig", oldRow.RequiredActorName)
	}

	newRow := got[1]
	if newRow.Task != task.ID {
		t.Errorf("got TaskID %q, want %q", newRow.Task, task.ID)
	}
	if newRow.Project != "horndb" {
		t.Errorf("got ProjectID %q, want horndb", newRow.Project)
	}
	if newRow.ProjectName != "HornDB" {
		t.Errorf("got ProjectName %q, want HornDB", newRow.ProjectName)
	}
	if newRow.URL != prNew.URL {
		t.Errorf("got URL %q, want %q", newRow.URL, prNew.URL)
	}
	if newRow.RequiredActorName != nil {
		t.Errorf("got RequiredActorName %v, want nil", newRow.RequiredActorName)
	}
}

// TestListAwaitingApprovalsCoversEveryKind: WL-REQ-124's queue is one fact
// family over every governed entity, so the reader correlates a deliverable
// and a task the same way it already correlates a PR and a doc — each to its
// own project, none of them dropped for want of a task in between.
func TestListAwaitingApprovalsCoversEveryKind(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()
	task := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "horndb", Title: "the pr's task", Body: "b", Priority: "medium",
		Kind: "feature", CreatedBy: "stig",
	})
	pr := PullRequest{
		Repo: "sunstoneinstitute/q", Number: 1, Title: "a pr", State: "open",
		HeadRef: task.ID + "-pr", HeadSHA: "sha1",
		URL: "https://github.com/sunstoneinstitute/q/pull/1", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, pr, ""); err != nil {
		t.Fatal(err)
	}
	doc := docForApproval(t, s, "029-every-kind", 29)
	del, err := createDeliverable(s, DeliverableInput{
		ProjectID: "horndb", Name: "the casualties dataset",
		URL: "https://example.org/casualties", CreatedBy: "stig",
	})
	if err != nil {
		t.Fatal(err)
	}
	reviewed := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "horndb", Title: "a plan worth reviewing", Body: "b",
		Priority: "medium", Kind: "feature", CreatedBy: "stig",
	})

	// Seeded oldest first, in the order the assertions below expect back.
	seeds := []struct {
		age  time.Duration
		kind string
		id   string
	}{
		{4 * time.Hour, "pr", PREntityID(pr.Repo, pr.Number)},
		{3 * time.Hour, "doc", DocEntityID(doc.ID)},
		{2 * time.Hour, "deliverable", del.ID},
		{1 * time.Hour, "task", reviewed.ID},
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, sd := range seeds {
		if _, err := InsertAwaitingApproval(tx, taskTestNow.Add(-sd.age),
			sd.kind, sd.id, "rev1", "", nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	got, err := s.ListAwaitingApprovals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ kind, title, url, taskID string }{
		{"pr", "a pr", pr.URL, task.ID},
		{"doc", string(doc.Title), "/projects/horndb/spec/29", ""},
		{"deliverable", del.Name, "https://example.org/casualties", ""},
		{"task", string(reviewed.Title), "/tasks/" + reviewed.ID, ""},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d rows, want one per kind: %+v", len(got), got)
	}
	for i, w := range want {
		row := got[i]
		if row.EntityKind != w.kind || row.Title != w.title || row.URL != w.url ||
			row.Task != w.taskID {
			t.Errorf("row %d = kind %q title %q url %q task %q; want %q/%q/%q/%q",
				i, row.EntityKind, row.Title, row.URL, row.Task,
				w.kind, w.title, w.url, w.taskID)
		}
		if row.Project != "horndb" || row.ProjectName != "HornDB" {
			t.Errorf("row %d (%s) project = %q/%q, want horndb/HornDB",
				i, w.kind, row.Project, row.ProjectName)
		}
	}
}

// TestApprovalsAwaitingCountsEveryKind: the Home page badge counts through
// the same joins, so a role-scoped lane on a deliverable lands on that
// deliverable's project.
func TestApprovalsAwaitingCountsEveryKind(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()
	del, err := createDeliverable(s, DeliverableInput{
		ProjectID: "horndb", Name: "the report", CreatedBy: "stig",
	})
	if err != nil {
		t.Fatal(err)
	}
	role := "science-leads"
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InsertAwaitingApproval(tx, taskTestNow, "deliverable",
		del.ID, "rev1", "", &role, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	got, err := s.ApprovalsAwaiting(ctx, "stig", []string{"science-leads"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ProjectID != "horndb" || got[0].Count != 1 {
		t.Errorf("ApprovalsAwaiting = %+v, want horndb:1 (the deliverable lane)", got)
	}
}

// docForApproval creates a doc in the horndb project openTaskStore seeds, for
// the two doc-approval tests below.
func docForApproval(t *testing.T, s *Store, slug string, number int) *model.Doc {
	t.Helper()
	return mustCreateDoc(t, s, DocInput{
		Project: "horndb", Kind: "spec", Number: number, Slug: slug,
		Body: specBody, CreatedBy: "stig",
	})
}

// assignDocReviewers runs SetDocReviewers through RecordDocEvent, the way
// the API will, as "stig" — docForApproval's CreatedBy, so the default owner
// (WL-REQ-170's authority for this call).
func assignDocReviewers(t *testing.T, s *Store, docID int64, reviewers []string) {
	t.Helper()
	_, _, err := s.RecordDocEvent(t.Context(), "set_reviewers", "cli",
		fmt.Sprintf("doc-reviewers-%d", docEventSeq.Add(1)), "doc.reviewers_changed", nil,
		func(tx *sql.Tx, eventID int64) error {
			return SetDocReviewers(tx, taskTestNow, docID, "stig", model.SetDocReviewersInput{Reviewers: reviewers}, eventID)
		})
	if err != nil {
		t.Fatalf("assign reviewers %v to doc %d: %v", reviewers, docID, err)
	}
}

// TestSetDocReviewersDedupes: a set naming one reviewer twice. The list is a set, so the repeat collapses instead of
// tripping doc_reviewers_pkey into a 500.
func TestSetDocReviewersDedupes(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	doc := docForApproval(t, s, "025-dedupe", 26)
	assignDocReviewers(t, s, doc.ID, []string{"stig", "stig"})

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	got, err := docReviewers(tx, doc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"stig"}) {
		t.Errorf("reviewers = %v, want [stig]", got)
	}
}

// TestSetDocReviewersConcurrentAdds: adds read the set under the document
// row's lock, so none drops another's.
func TestSetDocReviewersConcurrentAdds(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	doc := docForApproval(t, s, "025-concurrent", 27)
	want := []string{"a1", "a2", "a3", "a4", "a5", "a6"}
	var wg sync.WaitGroup
	for _, r := range want {
		if err := s.CreateActor(t.Context(), r, "human", r, false); err != nil {
			t.Fatalf("create actor: %v", err)
		}
	}
	for _, r := range want {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := s.RecordDocEvent(t.Context(), "set_reviewers", "cli",
				"doc-reviewers-add-"+r, "doc.reviewers_changed", nil,
				func(tx *sql.Tx, eventID int64) error {
					return SetDocReviewers(tx, taskTestNow, doc.ID, "stig",
						model.SetDocReviewersInput{Add: []string{r}}, eventID)
				})
			if err != nil {
				t.Errorf("add %s: %v", r, err)
			}
		}()
	}
	wg.Wait()
	got, err := s.docReviewersCtx(t.Context(), doc.ID)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("reviewers = %v, want %v", got, want)
	}
}

// TestSetDocReviewersApprovedIsLocked: a reviewer whose approval stands on the
// current version cannot be removed, the set is left as it was, and others can
// still be removed (WL-RULE-1882).
func TestSetDocReviewersApprovedIsLocked(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	doc := docForApproval(t, s, "025-locked", 28)
	for _, r := range []string{"ann", "ben"} {
		if err := s.CreateActor(t.Context(), r, "human", r, false); err != nil {
			t.Fatalf("create actor: %v", err)
		}
	}
	assignDocReviewers(t, s, doc.ID, []string{"ann", "ben"})
	if _, err := s.db.Exec(
		`INSERT INTO approvals (entity_kind, entity_id, subject_revision, lane, required_actor, resolving_actor, state, created_at, created_by, resolved_at)
		 VALUES ('doc', $1, $2, 'ann', 'ann', 'ann', 'approved', now(), 'stig', now())`,
		DocEntityID(doc.ID), strconv.Itoa(doc.Version)); err != nil {
		t.Fatalf("seed approval: %v", err)
	}
	remove := func(r ...string) error {
		_, _, err := s.RecordDocEvent(t.Context(), "set_reviewers", "cli",
			fmt.Sprintf("doc-reviewers-%d", docEventSeq.Add(1)), "doc.reviewers_changed", nil,
			func(tx *sql.Tx, eventID int64) error {
				return SetDocReviewers(tx, taskTestNow, doc.ID, "stig", model.SetDocReviewersInput{Remove: r}, eventID)
			})
		return err
	}
	if err := remove("ben", "ann"); !errors.Is(err, ErrReviewerLocked) {
		t.Fatalf("remove approved reviewer = %v, want ErrReviewerLocked", err)
	}
	if got, _ := s.docReviewersCtx(t.Context(), doc.ID); len(got) != 2 {
		t.Errorf("reviewers after refusal = %v, want both", got)
	}
	if err := remove("ben"); err != nil {
		t.Errorf("remove the other reviewer: %v", err)
	}
}

// TestRequestDocApprovalOpensOneLanePerReviewer is WL-REQ-170's reviewer set:
// every assigned reviewer gets an own awaiting row on the same revision, and
// stays assigned across a later revision — WL-359's durable set, read fresh
// each call rather than named by the caller. Migration 0038's key allowed
// only one row per revision, so this is also the case 0057 exists for.
// Re-running must stay a no-op, which is what proves the widened ON
// CONFLICT list still infers the index.
func TestRequestDocApprovalOpensOneLanePerReviewer(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	if err := s.CreateActor(t.Context(), "ada", "human", "Ada", false); err != nil {
		t.Fatal(err)
	}
	doc := docForApproval(t, s, "025-lanes", 25)
	assignDocReviewers(t, s, doc.ID, []string{"stig", "ada"})

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := RequestDocApproval(tx, taskTestNow, doc.ID, 1); err != nil {
		t.Fatal(err)
	}
	// Twice: the requirement is materialized on every doc event that reads
	// the reviewer set, so duplicate calls must not duplicate lanes.
	if err := RequestDocApproval(tx, taskTestNow, doc.ID, 1); err != nil {
		t.Fatal(err)
	}
	// A newer revision is a separate set of lanes, not a reuse of these —
	// but the same durable reviewer set as before, since nothing reassigned
	// it.
	if err := RequestDocApproval(tx, taskTestNow, doc.ID, 2); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	rows, err := s.ListAwaitingApprovals(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range rows {
		if r.RequiredActor == nil {
			t.Fatalf("row %d has no required_actor: %+v", r.ID, r)
		}
		got[*r.RequiredActor+"@"+r.SubjectRevision] = r.EntityID
	}
	want := map[string]string{
		"stig@1": DocEntityID(doc.ID),
		"ada@1":  DocEntityID(doc.ID),
		"stig@2": DocEntityID(doc.ID),
		"ada@2":  DocEntityID(doc.ID),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("lanes = %v, want %v", got, want)
	}
}

// TestListAwaitingApprovalsIncludesDocs: the queue is per entity_kind, and a
// doc reaches its project directly, with no task between. The inner joins the
// PR-only query used would have dropped the doc row entirely.
func TestListAwaitingApprovalsIncludesDocs(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()
	task := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "horndb", Title: "t", Body: "b", Priority: "medium",
		Kind: "feature", CreatedBy: "stig",
	})
	pr := PullRequest{
		Repo: "sunstoneinstitute/q", Number: 1, Title: "a pr", State: "open",
		HeadRef: task.ID + "-pr", HeadSHA: "sha1",
		URL: "https://github.com/sunstoneinstitute/q/pull/1", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, pr, ""); err != nil {
		t.Fatal(err)
	}
	doc := docForApproval(t, s, "026-queue", 26)
	assignDocReviewers(t, s, doc.ID, []string{"stig"})

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InsertAwaitingApproval(tx, taskTestNow.Add(-time.Hour), "pr",
		PREntityID(pr.Repo, pr.Number), "sha1", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := RequestDocApproval(tx, taskTestNow, doc.ID, 1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	rows, err := s.ListAwaitingApprovals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want the pr row and the doc row: %+v", len(rows), rows)
	}
	prRow, docRow := rows[0], rows[1]
	if prRow.EntityKind != "pr" || docRow.EntityKind != "doc" {
		t.Fatalf("got kinds %q, %q; want pr then doc (oldest first)",
			prRow.EntityKind, docRow.EntityKind)
	}
	if prRow.Title != "a pr" || prRow.URL != pr.URL || prRow.Task != task.ID {
		t.Errorf("pr row = %+v, want the PR's own title/url/task", prRow)
	}
	if docRow.Title != string(doc.Title) {
		t.Errorf("doc row Title = %q, want %q", docRow.Title, doc.Title)
	}
	if want := "/projects/horndb/spec/26"; docRow.URL != want {
		t.Errorf("doc row URL = %q, want %q", docRow.URL, want)
	}
	if docRow.Task != "" {
		t.Errorf("doc row TaskID = %q, want empty: a doc hangs off no task", docRow.Task)
	}
	if docRow.Project != "horndb" || docRow.ProjectName != "HornDB" {
		t.Errorf("doc row project = %q/%q, want horndb/HornDB",
			docRow.Project, docRow.ProjectName)
	}

	// The per-project badge counts both kinds through the same joins.
	counts, err := s.ApprovalsAwaiting(ctx, "stig", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(counts) != 1 || counts[0].ProjectID != "horndb" || counts[0].Count != 1 {
		t.Errorf("ApprovalsAwaiting = %+v, want horndb:1 (the doc lane)", counts)
	}
}

// TestListAwaitingApprovalsExcludesMergedOrClosedPR is WL-663's regression: a
// PR's approval row must drop out of the queue once the PR itself is
// merged/closed, even though the approval is still 'awaiting'. A PR-kind
// approval with no pull_requests row yet (not ingested) must still list --
// that's the existing invariant approvalEntityJoins documents, not something
// this fix may break.
func TestListAwaitingApprovalsExcludesMergedOrClosedPR(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t) // project "horndb", actor "stig"
	ctx := t.Context()
	task := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "horndb", Title: "t", Body: "b", Priority: "medium",
		Kind: "feature", CreatedBy: "stig",
	})

	prOpen := PullRequest{
		Repo: "sunstoneinstitute/q", Number: 1, Title: "open pr", State: "open",
		HeadRef: task.ID + "-open", HeadSHA: "sha-open",
		URL: "https://github.com/sunstoneinstitute/q/pull/1", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, prOpen, ""); err != nil {
		t.Fatal(err)
	}
	prMerged := PullRequest{
		Repo: "sunstoneinstitute/q", Number: 2, Title: "merged pr", State: "merged",
		HeadRef: task.ID + "-merged", HeadSHA: "sha-merged",
		URL: "https://github.com/sunstoneinstitute/q/pull/2", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, prMerged, ""); err != nil {
		t.Fatal(err)
	}
	prClosed := PullRequest{
		Repo: "sunstoneinstitute/q", Number: 3, Title: "closed pr", State: "closed",
		HeadRef: task.ID + "-closed", HeadSHA: "sha-closed",
		URL: "https://github.com/sunstoneinstitute/q/pull/3", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, prClosed, ""); err != nil {
		t.Fatal(err)
	}
	noRowEntityID := PREntityID("sunstoneinstitute/q", 4)

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []struct {
		entityID, revision string
	}{
		{PREntityID(prOpen.Repo, prOpen.Number), "sha-open"},
		{PREntityID(prMerged.Repo, prMerged.Number), "sha-merged"},
		{PREntityID(prClosed.Repo, prClosed.Number), "sha-closed"},
		{noRowEntityID, "sha-none"},
	} {
		if _, err := InsertAwaitingApproval(tx, taskTestNow, "pr", in.entityID, in.revision, "", nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	got, err := s.ListAwaitingApprovals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, r := range got {
		ids[r.EntityID] = true
	}
	if !ids[PREntityID(prOpen.Repo, prOpen.Number)] {
		t.Errorf("open PR's approval missing from %+v", got)
	}
	if !ids[noRowEntityID] {
		t.Errorf("no-pull_requests-row approval missing from %+v", got)
	}
	if ids[PREntityID(prMerged.Repo, prMerged.Number)] || ids[PREntityID(prClosed.Repo, prClosed.Number)] {
		t.Errorf("merged/closed PR approvals must not appear: %+v", got)
	}
	if len(got) != 2 {
		t.Errorf("got %d rows, want 2: %+v", len(got), got)
	}
}

// TestApprovalsAwaitingExcludesMergedPR is the same regression against the
// per-project badge count: a merged PR's approval must not add to the tally.
func TestApprovalsAwaitingExcludesMergedPR(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t) // project "horndb", actor "stig"
	ctx := t.Context()
	task := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "horndb", Title: "t", Body: "b", Priority: "medium",
		Kind: "feature", CreatedBy: "stig",
	})
	prOpen := PullRequest{
		Repo: "sunstoneinstitute/q", Number: 1, Title: "open pr", State: "open",
		HeadRef: task.ID + "-open", HeadSHA: "sha-open",
		URL: "https://github.com/sunstoneinstitute/q/pull/1", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, prOpen, ""); err != nil {
		t.Fatal(err)
	}
	prMerged := PullRequest{
		Repo: "sunstoneinstitute/q", Number: 2, Title: "merged pr", State: "merged",
		HeadRef: task.ID + "-merged", HeadSHA: "sha-merged",
		URL: "https://github.com/sunstoneinstitute/q/pull/2", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, prMerged, ""); err != nil {
		t.Fatal(err)
	}

	actorStig := "stig"
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InsertAwaitingApproval(tx, taskTestNow, "pr",
		PREntityID(prOpen.Repo, prOpen.Number), "sha-open", "", nil, &actorStig, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := InsertAwaitingApproval(tx, taskTestNow, "pr",
		PREntityID(prMerged.Repo, prMerged.Number), "sha-merged", "", nil, &actorStig, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	got, err := s.ApprovalsAwaiting(ctx, "stig", nil)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, c := range got {
		total += c.Count
	}
	if total != 1 {
		t.Fatalf("got total %d, want 1 (the merged PR's approval must not count): %+v", total, got)
	}
}

// TestListInboxReviewsExcludesMergedOrClosedPR is the same regression against
// GET /inbox's review bucket reader.
func TestListInboxReviewsExcludesMergedOrClosedPR(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()
	task := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "horndb", Title: "t", Body: "b", Priority: "medium",
		Kind: "feature", CreatedBy: "stig",
	})
	prOpen := PullRequest{
		Repo: "sunstoneinstitute/q", Number: 1, Title: "open pr", State: "open",
		HeadRef: task.ID + "-open", HeadSHA: "sha-open",
		URL: "https://github.com/sunstoneinstitute/q/pull/1", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, prOpen, ""); err != nil {
		t.Fatal(err)
	}
	prMerged := PullRequest{
		Repo: "sunstoneinstitute/q", Number: 2, Title: "merged pr", State: "merged",
		HeadRef: task.ID + "-merged", HeadSHA: "sha-merged",
		URL: "https://github.com/sunstoneinstitute/q/pull/2", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, prMerged, ""); err != nil {
		t.Fatal(err)
	}
	noRowEntityID := PREntityID("sunstoneinstitute/q", 3)

	seedApprovalRow(t, s, "pr", PREntityID(prOpen.Repo, prOpen.Number), "sha-open",
		nil, nil, "awaiting", taskTestNow)
	seedApprovalRow(t, s, "pr", PREntityID(prMerged.Repo, prMerged.Number), "sha-merged",
		nil, nil, "changes_requested", taskTestNow)
	seedApprovalRow(t, s, "pr", noRowEntityID, "sha-none",
		nil, nil, "awaiting", taskTestNow)

	got, err := s.ListInboxReviews(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, r := range got {
		ids[r.EntityID] = true
	}
	if !ids[PREntityID(prOpen.Repo, prOpen.Number)] {
		t.Errorf("open PR's review missing from %+v", got)
	}
	if !ids[noRowEntityID] {
		t.Errorf("no-pull_requests-row review missing from %+v", got)
	}
	if ids[PREntityID(prMerged.Repo, prMerged.Number)] {
		t.Errorf("merged PR's review must not appear: %+v", got)
	}
	if len(got) != 2 {
		t.Errorf("got %d rows, want 2: %+v", len(got), got)
	}
}

// seedApprovalRow inserts one approvals row directly, committed against s.db
// rather than an open tx -- ListInboxReviews and HasInboxItems both read
// through s.db, and these fixtures need states (changes_requested, resolved)
// and created_at values InsertAwaitingApproval's always-'awaiting'/now shape
// cannot produce.
func seedApprovalRow(t *testing.T, s *Store, entityKind, entityID, subjectRevision string,
	requiredRole, requiredActor *string, state string, createdAt time.Time) int64 {
	t.Helper()
	var id int64
	err := s.db.QueryRowContext(t.Context(),
		`INSERT INTO approvals
		   (entity_kind, entity_id, subject_revision, required_role, required_actor, state, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
		entityKind, entityID, subjectRevision, requiredRole, requiredActor, state, createdAt,
	).Scan(&id)
	if err != nil {
		t.Fatalf("seed approval %s %s: %v", entityKind, entityID, err)
	}
	return id
}

// TestListInboxReviews: WL-REQ-347's org-wide read, oldest first, no
// membership predicate (that lives in the pure assembly per WL-REQ-347).
func TestListInboxReviews(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t) // project "horndb" (key HDB), actor "stig"
	ctx := t.Context()
	if err := s.CreateProject(ctx, "acme", "Acme", "ACM"); err != nil {
		t.Fatal(err)
	}

	taskH := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "horndb", Title: "h", Body: "b", Priority: "medium",
		Kind: "feature", CreatedBy: "stig",
	})
	taskA := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "acme", Title: "a", Body: "b", Priority: "medium",
		Kind: "feature", CreatedBy: "stig",
	})

	prH := PullRequest{
		Repo: "sunstoneinstitute/h", Number: 1, Title: "h pr", State: "open",
		HeadRef: taskH.ID + "-fix", HeadSHA: "sha1",
		URL: "https://github.com/sunstoneinstitute/h/pull/1", OpenedAt: taskTestNow,
		Author: "h-login",
	}
	if _, err := upsertPR(t, s, prH, ""); err != nil {
		t.Fatal(err)
	}
	prA := PullRequest{
		Repo: "sunstoneinstitute/a", Number: 1, Title: "a pr", State: "open",
		HeadRef: taskA.ID + "-fix", HeadSHA: "sha2",
		URL: "https://github.com/sunstoneinstitute/a/pull/1", OpenedAt: taskTestNow,
		Author: "a-login",
	}
	if _, err := upsertPR(t, s, prA, ""); err != nil {
		t.Fatal(err)
	}
	prClosed := PullRequest{
		Repo: "sunstoneinstitute/h", Number: 2, Title: "closed pr", State: "open",
		HeadRef: taskH.ID + "-old", HeadSHA: "sha3",
		URL: "https://github.com/sunstoneinstitute/h/pull/2", OpenedAt: taskTestNow,
	}
	if _, err := upsertPR(t, s, prClosed, ""); err != nil {
		t.Fatal(err)
	}

	role := "science-leads"
	// prH's approval is the oldest (an hour before prA's) and carries a
	// required_role lane instead of a required_actor.
	seedApprovalRow(t, s, "pr", PREntityID(prH.Repo, prH.Number), "sha1",
		&role, nil, "changes_requested", taskTestNow.Add(-time.Hour))
	seedApprovalRow(t, s, "pr", PREntityID(prA.Repo, prA.Number), "sha2",
		nil, nil, "awaiting", taskTestNow)
	// Resolved -- must not appear.
	seedApprovalRow(t, s, "pr", PREntityID(prClosed.Repo, prClosed.Number), "sha3",
		nil, nil, "approved", taskTestNow)
	// A doc-kind approval -- must not appear (entity_kind filter).
	seedApprovalRow(t, s, "doc", "doc:999", "1", nil, nil, "awaiting", taskTestNow)

	got, err := s.ListInboxReviews(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d rows, want 2 (only the two open pr approvals): %+v", len(got), got)
	}
	if got[0].EntityID != PREntityID(prH.Repo, prH.Number) || got[1].EntityID != PREntityID(prA.Repo, prA.Number) {
		t.Fatalf("got entity ids %q, %q, want prH then prA (oldest first)",
			got[0].EntityID, got[1].EntityID)
	}
	if got[0].Project != "horndb" || got[1].Project != "acme" {
		t.Errorf("got projects %q, %q, want horndb, acme", got[0].Project, got[1].Project)
	}
	if got[0].AuthorLogin != "h-login" || got[1].AuthorLogin != "a-login" {
		t.Errorf("got author logins %q, %q, want h-login, a-login", got[0].AuthorLogin, got[1].AuthorLogin)
	}
	if got[0].Title != "h pr" || got[0].URL != prH.URL {
		t.Errorf("got title/url %q/%q, want %q/%q", got[0].Title, got[0].URL, "h pr", prH.URL)
	}
	if got[0].RequiredRole == nil || *got[0].RequiredRole != role {
		t.Errorf("got[0].RequiredRole = %v, want %q", got[0].RequiredRole, role)
	}
	if got[0].RequiredActor != nil {
		t.Errorf("got[0].RequiredActor = %v, want nil", got[0].RequiredActor)
	}
	if got[1].RequiredRole != nil || got[1].RequiredActor != nil {
		t.Errorf("got[1] role/actor = %v/%v, want nil/nil", got[1].RequiredRole, got[1].RequiredActor)
	}
}

// TestHasInboxItems: WL-REQ-333's existence check, one subtest per branch the
// brief names, each proving that branch alone (no other qualifying item for
// the actor under test) rather than just an incidental true/false.
func TestHasInboxItems(t *testing.T) {
	t.Parallel()

	t.Run("empty database", func(t *testing.T) {
		t.Parallel()
		s := OpenTestStore(t)
		got, err := s.HasInboxItems(t.Context(), "nobody")
		if err != nil {
			t.Fatal(err)
		}
		if got {
			t.Error("got true, want false: nothing exists")
		}
	})

	t.Run("assigned review", func(t *testing.T) {
		t.Parallel()
		s := openTaskStore(t) // project "horndb", actor "stig"
		ctx := t.Context()
		if err := s.CreateActor(ctx, "reviewer1", "human", "Reviewer One", false); err != nil {
			t.Fatal(err)
		}
		task := createTask(t, s, taskTestNow, TaskInput{
			ProjectID: "horndb", Title: "t", Body: "b", Priority: "medium",
			Kind: "feature", CreatedBy: "stig",
		})
		pr := PullRequest{
			Repo: "sunstoneinstitute/h", Number: 1, Title: "pr", State: "open",
			HeadRef: task.ID + "-fix", HeadSHA: "sha1",
			URL: "https://github.com/sunstoneinstitute/h/pull/1", OpenedAt: taskTestNow,
		}
		if _, err := upsertPR(t, s, pr, ""); err != nil {
			t.Fatal(err)
		}
		reviewer := "reviewer1"
		seedApprovalRow(t, s, "pr", PREntityID(pr.Repo, pr.Number), "sha1",
			nil, &reviewer, "awaiting", taskTestNow)

		// reviewer1 holds no project membership -- assignment alone must
		// answer the check.
		got, err := s.HasInboxItems(ctx, "reviewer1")
		if err != nil {
			t.Fatal(err)
		}
		if !got {
			t.Error("got false, want true: reviewer1 is the review's required_actor")
		}
	})

	t.Run("unassigned review in a led project", func(t *testing.T) {
		t.Parallel()
		s := openTaskStore(t) // project "horndb", actor "stig" leads it
		ctx := t.Context()
		if err := s.CreateActor(ctx, "creator2", "human", "Creator Two", false); err != nil {
			t.Fatal(err)
		}
		task := createTask(t, s, taskTestNow, TaskInput{
			ProjectID: "horndb", Title: "t", Body: "b", Priority: "medium",
			Kind: "feature", CreatedBy: "creator2",
		})
		pr := PullRequest{
			Repo: "sunstoneinstitute/h", Number: 1, Title: "pr", State: "open",
			HeadRef: task.ID + "-fix", HeadSHA: "sha1",
			URL: "https://github.com/sunstoneinstitute/h/pull/1", OpenedAt: taskTestNow,
		}
		if _, err := upsertPR(t, s, pr, ""); err != nil {
			t.Fatal(err)
		}
		seedApprovalRow(t, s, "pr", PREntityID(pr.Repo, pr.Number), "sha1",
			nil, nil, "awaiting", taskTestNow)

		// stig neither created nor is assigned this task, and the review
		// names no required_actor -- only the led-project bucket applies.
		got, err := s.HasInboxItems(ctx, "stig")
		if err != nil {
			t.Fatal(err)
		}
		if !got {
			t.Error("got false, want true: stig leads horndb and the review is unassigned")
		}
	})

	// WL-663 regression: bucket 2 (unassigned, led project) must not fire
	// once the PR itself is merged, even though the approval is still
	// 'awaiting'. Bucket 2 inner-joins pull_requests, so unlike bucket 1
	// there is no not-yet-correlated case to cover here.
	t.Run("unassigned review in a led project, PR merged", func(t *testing.T) {
		t.Parallel()
		s := openTaskStore(t) // project "horndb", actor "stig" leads it
		ctx := t.Context()
		if err := s.CreateActor(ctx, "creator6", "human", "Creator Six", false); err != nil {
			t.Fatal(err)
		}
		task := createTask(t, s, taskTestNow, TaskInput{
			ProjectID: "horndb", Title: "t", Body: "b", Priority: "medium",
			Kind: "feature", CreatedBy: "creator6",
		})
		// Bucket 6 (other active-state work in a member project) must not
		// mask what this test checks -- park the task in a terminal state so
		// only bucket 2's own PR-state filter is exercised.
		setTaskState(t, s, task.ID, "merged")
		pr := PullRequest{
			Repo: "sunstoneinstitute/h", Number: 1, Title: "pr", State: "merged",
			HeadRef: task.ID + "-fix", HeadSHA: "sha1",
			URL: "https://github.com/sunstoneinstitute/h/pull/1", OpenedAt: taskTestNow,
		}
		if _, err := upsertPR(t, s, pr, ""); err != nil {
			t.Fatal(err)
		}
		seedApprovalRow(t, s, "pr", PREntityID(pr.Repo, pr.Number), "sha1",
			nil, nil, "awaiting", taskTestNow)

		got, err := s.HasInboxItems(ctx, "stig")
		if err != nil {
			t.Fatal(err)
		}
		if got {
			t.Error("got true, want false: the review's PR is merged")
		}
	})

	t.Run("non-member with nothing", func(t *testing.T) {
		t.Parallel()
		s := openTaskStore(t) // project "horndb", actor "stig" leads it
		ctx := t.Context()
		if err := s.CreateActor(ctx, "outsider", "human", "Outsider", false); err != nil {
			t.Fatal(err)
		}
		// Noise: an active task and an assigned review, both stig's --
		// outsider must still see nothing.
		task := createTask(t, s, taskTestNow, TaskInput{
			ProjectID: "horndb", Title: "t", Body: "b", Priority: "medium",
			Kind: "feature", CreatedBy: "stig",
		})
		pr := PullRequest{
			Repo: "sunstoneinstitute/h", Number: 1, Title: "pr", State: "open",
			HeadRef: task.ID + "-fix", HeadSHA: "sha1",
			URL: "https://github.com/sunstoneinstitute/h/pull/1", OpenedAt: taskTestNow,
		}
		if _, err := upsertPR(t, s, pr, ""); err != nil {
			t.Fatal(err)
		}
		stig := "stig"
		seedApprovalRow(t, s, "pr", PREntityID(pr.Repo, pr.Number), "sha1",
			nil, &stig, "awaiting", taskTestNow)

		got, err := s.HasInboxItems(ctx, "outsider")
		if err != nil {
			t.Fatal(err)
		}
		if got {
			t.Error("got true, want false: outsider is not a member, lead, assignee, creator, or reviewer of anything")
		}
	})

	t.Run("active task the actor created", func(t *testing.T) {
		t.Parallel()
		s := openTaskStore(t) // project "horndb", actor "stig"
		ctx := t.Context()
		if err := s.CreateActor(ctx, "creator3", "human", "Creator Three", false); err != nil {
			t.Fatal(err)
		}
		createTask(t, s, taskTestNow, TaskInput{
			ProjectID: "horndb", Title: "t", Body: "b", Priority: "medium",
			Kind: "feature", CreatedBy: "creator3",
		})

		// creator3 holds no project membership -- authorship of the active
		// task alone must answer the check.
		got, err := s.HasInboxItems(ctx, "creator3")
		if err != nil {
			t.Fatal(err)
		}
		if !got {
			t.Error("got false, want true: creator3 created an active task")
		}
	})

	// WL-663 regression: bucket 1 (required_actor) must not fire once the
	// PR itself is merged, even though the approval is still 'awaiting'.
	t.Run("assigned review on a merged PR", func(t *testing.T) {
		t.Parallel()
		s := openTaskStore(t) // project "horndb", actor "stig"
		ctx := t.Context()
		if err := s.CreateActor(ctx, "reviewer4", "human", "Reviewer Four", false); err != nil {
			t.Fatal(err)
		}
		task := createTask(t, s, taskTestNow, TaskInput{
			ProjectID: "horndb", Title: "t", Body: "b", Priority: "medium",
			Kind: "feature", CreatedBy: "stig",
		})
		pr := PullRequest{
			Repo: "sunstoneinstitute/h", Number: 1, Title: "pr", State: "merged",
			HeadRef: task.ID + "-fix", HeadSHA: "sha1",
			URL: "https://github.com/sunstoneinstitute/h/pull/1", OpenedAt: taskTestNow,
		}
		if _, err := upsertPR(t, s, pr, ""); err != nil {
			t.Fatal(err)
		}
		reviewer := "reviewer4"
		seedApprovalRow(t, s, "pr", PREntityID(pr.Repo, pr.Number), "sha1",
			nil, &reviewer, "awaiting", taskTestNow)

		got, err := s.HasInboxItems(ctx, "reviewer4")
		if err != nil {
			t.Fatal(err)
		}
		if got {
			t.Error("got true, want false: the review's PR is merged")
		}
	})

	// A PR-kind approval whose pull_requests row hasn't been ingested yet
	// must still match -- the same not-yet-correlated invariant
	// approvalEntityJoins documents for the queue readers.
	t.Run("assigned review with no pull_requests row", func(t *testing.T) {
		t.Parallel()
		s := openTaskStore(t)
		ctx := t.Context()
		if err := s.CreateActor(ctx, "reviewer5", "human", "Reviewer Five", false); err != nil {
			t.Fatal(err)
		}
		reviewer := "reviewer5"
		seedApprovalRow(t, s, "pr", "sunstoneinstitute/h#99", "sha1",
			nil, &reviewer, "awaiting", taskTestNow)

		got, err := s.HasInboxItems(ctx, "reviewer5")
		if err != nil {
			t.Fatal(err)
		}
		if !got {
			t.Error("got false, want true: no pull_requests row must still match")
		}
	})

	// WL-REQ-347 bucket 3: an actor owns a review when they authored the PR
	// and somebody else is the required reviewer.
	t.Run("owned review, someone else required", func(t *testing.T) {
		t.Parallel()
		s := openTaskStore(t) // project "horndb", actor "stig" leads it
		ctx := t.Context()
		if err := s.UpsertHumanActor(ctx, "author1", "Author One", false, "author1gh", "", nil); err != nil {
			t.Fatal(err)
		}
		if err := s.CreateActor(ctx, "reviewer7", "human", "Reviewer Seven", false); err != nil {
			t.Fatal(err)
		}
		pr := PullRequest{
			Repo: "sunstoneinstitute/h", Number: 7, Title: "pr", State: "open",
			HeadRef: "no-task-fix", HeadSHA: "sha7",
			URL: "https://github.com/sunstoneinstitute/h/pull/7", OpenedAt: taskTestNow,
			Author: "author1gh",
		}
		if _, err := upsertPR(t, s, pr, ""); err != nil {
			t.Fatal(err)
		}
		reviewer := "reviewer7"
		seedApprovalRow(t, s, "pr", PREntityID(pr.Repo, pr.Number), "sha7",
			nil, &reviewer, "awaiting", taskTestNow)

		// author1 holds no project membership -- authorship plus a named
		// other reviewer alone must answer the check.
		got, err := s.HasInboxItems(ctx, "author1")
		if err != nil {
			t.Fatal(err)
		}
		if !got {
			t.Error("got false, want true: author1 owns the PR and reviewer7 is required")
		}
	})

	// WL-664 regression: a NULL required_actor means nobody else is
	// deciding, so WL-REQ-347's "owned" rule does not hold -- assembleInbox
	// would place this row in no bucket at all, and HasInboxItems must
	// agree.
	t.Run("authored review with no required reviewer", func(t *testing.T) {
		t.Parallel()
		s := openTaskStore(t) // project "horndb", actor "stig" leads it
		ctx := t.Context()
		if err := s.UpsertHumanActor(ctx, "author2", "Author Two", false, "author2gh", "", nil); err != nil {
			t.Fatal(err)
		}
		pr := PullRequest{
			Repo: "sunstoneinstitute/h", Number: 8, Title: "pr", State: "open",
			HeadRef: "no-task-fix-2", HeadSHA: "sha8",
			URL: "https://github.com/sunstoneinstitute/h/pull/8", OpenedAt: taskTestNow,
			Author: "author2gh",
		}
		if _, err := upsertPR(t, s, pr, ""); err != nil {
			t.Fatal(err)
		}
		seedApprovalRow(t, s, "pr", PREntityID(pr.Repo, pr.Number), "sha8",
			nil, nil, "awaiting", taskTestNow)

		// author2 authored the PR but nobody is named as required reviewer,
		// and author2 does not lead horndb.
		got, err := s.HasInboxItems(ctx, "author2")
		if err != nil {
			t.Fatal(err)
		}
		if got {
			t.Error("got true, want false: no required_actor means nobody else is deciding")
		}
	})
}

// mustWorklodeActor creates the system actor lane-keyed rows are created_by,
// so the created_by foreign key resolves.
func mustWorklodeActor(t *testing.T, s *Store) {
	t.Helper()
	if err := s.CreateActor(t.Context(), "worklode", "service", "Worklode", false); err != nil {
		t.Fatal(err)
	}
}

// TestApprovalLanesAreIndependentRows is WL-REQ-124's point: two lanes of one
// revision are two rows, not one row that the second insert deduplicates
// away.
func TestApprovalLanesAreIndependentRows(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	mustWorklodeActor(t, s)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	for _, lane := range []string{"methodology/science-lead", "methodology/domain-expert"} {
		ins, err := InsertAwaitingApproval(tx, now,
			"deliverable", "WL-DEL-1", "", lane,
			ptrTo("science-leads"), nil, ptrTo("worklode"))
		if err != nil || !ins {
			t.Fatalf("lane %s: inserted=%v err=%v", lane, ins, err)
		}
	}
	open, err := OpenApprovalsForEntity(tx, "deliverable", "WL-DEL-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 2 {
		t.Fatalf("open rows = %d, want 2 (one per lane)", len(open))
	}
	if open[0].Lane != "methodology/domain-expert" || open[1].Lane != "methodology/science-lead" {
		t.Errorf("got lanes %q, %q, want lane order", open[0].Lane, open[1].Lane)
	}
	if open[0].CreatedBy == nil || *open[0].CreatedBy != "worklode" {
		t.Errorf("created_by = %v, want worklode (it must round-trip)", open[0].CreatedBy)
	}
}

// TestApprovalLanesCoexistOnOneRevision is the widened unique key: 0064 keys
// on lane, so two lanes of one non-empty revision are not a conflict.
func TestApprovalLanesCoexistOnOneRevision(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	for _, lane := range []string{"lane-a", "lane-b"} {
		ins, err := InsertAwaitingApproval(tx, now,
			"doc", "doc:1", "7", lane, nil, nil, nil)
		if err != nil || !ins {
			t.Fatalf("lane %s: inserted=%v err=%v", lane, ins, err)
		}
	}
	open, err := OpenApprovalsForEntity(tx, "doc", "doc:1")
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 2 {
		t.Fatalf("open rows = %d, want 2 on one revision", len(open))
	}
}

// TestInsertAwaitingApprovalReportsWhetherItInserted covers the return that
// lets materialization count what actually changed: the second insert of a
// lane reports false and leaves one row.
func TestInsertAwaitingApprovalReportsWhetherItInserted(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	first, err := InsertAwaitingApproval(tx, now, "doc", "doc:2", "1", "lane-a", nil, nil, nil)
	if err != nil || !first {
		t.Fatalf("first insert: inserted=%v err=%v, want true/nil", first, err)
	}
	again, err := InsertAwaitingApproval(tx, now, "doc", "doc:2", "1", "lane-a", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if again {
		t.Error("re-inserting one lane reported an insert, want false")
	}
	var count int
	if err := tx.QueryRow(
		`SELECT count(*) FROM approvals WHERE entity_kind = 'doc' AND entity_id = 'doc:2'`,
	).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("got %d rows, want 1", count)
	}
}

// openApprovalID seeds one awaiting row and returns its id, for the decide
// tests below: they address a row by id, and InsertAwaitingApproval reports
// only whether it inserted.
func openApprovalID(t *testing.T, tx *sql.Tx, kind, entityID, revision, lane string) int64 {
	t.Helper()
	if _, err := InsertAwaitingApproval(tx, taskTestNow, kind, entityID, revision,
		lane, nil, nil, nil); err != nil {
		t.Fatalf("seed %s %s lane %q: %v", kind, entityID, lane, err)
	}
	a, err := OpenApprovalForLane(tx, kind, entityID, lane)
	if err != nil {
		t.Fatalf("read back %s %s lane %q: %v", kind, entityID, lane, err)
	}
	return a.ID
}

// TestDecideRefusesUndesignatedRevision: a decision binds the immutable
// revision the actor actually saw (WL-REQ-124), so a row that names none has
// nothing to bind. Until something designates one, the row is a visible gap
// in the queue, not a decidable item.
func TestDecideRefusesUndesignatedRevision(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t) // project "horndb", actor "stig"
	del, err := createDeliverable(s, DeliverableInput{
		ProjectID: "horndb", Name: "the report", CreatedBy: "stig",
	})
	if err != nil {
		t.Fatal(err)
	}
	tx := mustBegin(t, s)
	id := openApprovalID(t, tx, "deliverable", del.ID, "", "methodology/science-lead")

	_, err = DecideApproval(tx, DecideInput{
		ApprovalID: id, Decision: "approve", ActorID: "stig", Now: taskTestNow,
	})
	if !errors.Is(err, ErrNoRevision) {
		t.Fatalf("err = %v, want ErrNoRevision", err)
	}
}

// TestDecideSelfApprovalByCreatedBy is WL-REQ-124's refusal for the three kinds
// that record their author as an actor id: created_by is the author, and it
// compares to the decider directly — no GitHub login stands in between. An
// unknown author (NULL created_by) proves nothing, so it must not refuse. A
// plan is exempt: its author may approve it.
func TestDecideSelfApprovalByCreatedBy(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t) // project "horndb", actor "stig"
	ctx := t.Context()
	if err := s.CreateActor(ctx, "ada", "human", "Ada", false); err != nil {
		t.Fatal(err)
	}
	doc := docForApproval(t, s, "029-self", 129) // created_by "stig"
	del, err := createDeliverable(s, DeliverableInput{
		ProjectID: "horndb", Name: "ada's dataset", CreatedBy: "ada",
	})
	if err != nil {
		t.Fatal(err)
	}
	anon, err := createDeliverable(s, DeliverableInput{
		ProjectID: "horndb", Name: "nobody's dataset",
	})
	if err != nil {
		t.Fatal(err)
	}
	reviewed := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "horndb", Title: "stig's plan", Body: "b", Priority: "medium",
		Kind: "feature", CreatedBy: "stig",
	})
	plan := mustCreateDoc(t, s, DocInput{
		Project: "horndb", Kind: "plan", Slug: "029-self-plan",
		Body: planTaskBody("", "Self plan"), CreatedBy: "stig",
	})

	for _, tc := range []struct {
		name, kind, entityID string
		want                 error
	}{
		{"doc the decider wrote", "doc", DocEntityID(doc.ID), ErrSelfApproval},
		{"task the decider filed", "task", reviewed.ID, ErrSelfApproval},
		{"plan the decider wrote", "doc", DocEntityID(plan.ID), nil},
		{"deliverable somebody else created", "deliverable", del.ID, nil},
		{"deliverable with no recorded author", "deliverable", anon.ID, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := mustBegin(t, s)
			id := openApprovalID(t, tx, tc.kind, tc.entityID, "rev1", tc.name)
			got, err := DecideApproval(tx, DecideInput{
				ApprovalID: id, Decision: "approve", ActorID: "stig", Now: taskTestNow,
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if tc.want == nil && got.State != "approved" {
				t.Errorf("state = %q, want approved", got.State)
			}
		})
	}
}

// TestOpenApprovalForLaneSelectsOnlyItsLane: with several lanes open, the
// per-lane reader must not hand back a neighbouring lane's row.
func TestOpenApprovalForLaneSelectsOnlyItsLane(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	for _, lane := range []string{"", "lane-a", "lane-b"} {
		if _, err := InsertAwaitingApproval(tx, now,
			"doc", "doc:3", "1", lane, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, lane := range []string{"", "lane-a", "lane-b"} {
		got, err := OpenApprovalForLane(tx, "doc", "doc:3", lane)
		if err != nil {
			t.Fatalf("lane %q: %v", lane, err)
		}
		if got.Lane != lane {
			t.Errorf("lane %q: got row of lane %q", lane, got.Lane)
		}
	}
	if _, err := OpenApprovalForLane(tx, "doc", "doc:3", "lane-missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("absent lane: got err %v, want ErrNotFound", err)
	}
}

// mustInsertAwaiting inserts an unlaned 'awaiting' approval at revision and
// fails the test on error — the shared setup the designation tests below
// need, without the per-call InsertAwaitingApproval/error-check boilerplate.
func mustInsertAwaiting(t *testing.T, tx *sql.Tx, now time.Time,
	entityKind, entityID, revision string, requiredRole, requiredActor *string) {
	t.Helper()
	if _, err := InsertAwaitingApproval(tx, now, entityKind, entityID, revision, "",
		requiredRole, requiredActor, nil); err != nil {
		t.Fatalf("insert awaiting %s %s@%s: %v", entityKind, entityID, revision, err)
	}
}

// mustOpenApproval reads the unlaned open row and fails the test on error.
func mustOpenApproval(t *testing.T, tx *sql.Tx, entityKind, entityID string) *Approval {
	t.Helper()
	a, err := OpenApprovalForLane(tx, entityKind, entityID, "")
	if err != nil {
		t.Fatalf("open approval %s %s: %v", entityKind, entityID, err)
	}
	return a
}

// mustResolve resolves id to state and fails the test on error.
func mustResolve(t *testing.T, tx *sql.Tx, id int64, state string, now time.Time) {
	t.Helper()
	if err := ResolveApproval(tx, id, state, nil, now); err != nil {
		t.Fatalf("resolve approval %d to %q: %v", id, state, err)
	}
}

// TestDesignateRevisionMintsCandidateAfterDecision is WL-REQ-124's "only
// decided history exists" branch: the approved row keeps its exact revision
// and a fresh awaiting candidate opens at the new one, inheriting the role
// requirement the decided row carried.
func TestDesignateRevisionMintsCandidateAfterDecision(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	role := "science-leads"
	mustInsertAwaiting(t, tx, now, "pr", "acme/site#7", "aaa111", &role, nil)
	ap := mustOpenApproval(t, tx, "pr", "acme/site#7")
	mustResolve(t, tx, ap.ID, "approved", now)

	out, _, err := DesignateRevision(tx, now, "pr", "acme/site#7", "bbb222")
	if err != nil {
		t.Fatal(err)
	}
	if out != RevisionCandidate {
		t.Fatalf("outcome = %v, want RevisionCandidate", out)
	}
	rows, err := ListApprovalsForEntity(tx, "pr", "acme/site#7")
	if err != nil {
		t.Fatal(err)
	}
	// The approved row keeps aaa111; the candidate is awaiting at bbb222
	// and inherited the role requirement.
	if len(rows) != 2 || rows[0].State != "awaiting" ||
		rows[0].SubjectRevision != "bbb222" || rows[0].RequiredRole == nil ||
		rows[1].SubjectRevision != "aaa111" || rows[1].State != "approved" {
		t.Errorf("unexpected history: %+v", rows)
	}
}

// TestDesignateRevisionRebindsOpenRow is the "never decided" branch: the
// still-open row moves to the new revision in place, so history stays one
// row long.
func TestDesignateRevisionRebindsOpenRow(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	mustInsertAwaiting(t, tx, now, "pr", "acme/site#20", "aaa111", nil, nil)

	out, _, err := DesignateRevision(tx, now, "pr", "acme/site#20", "bbb222")
	if err != nil {
		t.Fatal(err)
	}
	if out != RevisionRebind {
		t.Fatalf("outcome = %v, want RevisionRebind", out)
	}
	rows, err := ListApprovalsForEntity(tx, "pr", "acme/site#20")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].SubjectRevision != "bbb222" || rows[0].State != "awaiting" {
		t.Errorf("unexpected history: %+v, want one rebound row", rows)
	}
}

// TestDesignateRevisionAlreadyBoundIsNoop: designating the revision a row
// already carries — open or decided — must not mint a duplicate.
func TestDesignateRevisionAlreadyBoundIsNoop(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	role := "science-leads"
	mustInsertAwaiting(t, tx, now, "pr", "acme/site#21", "aaa111", &role, nil)
	ap := mustOpenApproval(t, tx, "pr", "acme/site#21")
	mustResolve(t, tx, ap.ID, "approved", now)

	first, _, err := DesignateRevision(tx, now, "pr", "acme/site#21", "bbb222")
	if err != nil {
		t.Fatal(err)
	}
	if first != RevisionCandidate {
		t.Fatalf("first outcome = %v, want RevisionCandidate", first)
	}
	second, _, err := DesignateRevision(tx, now, "pr", "acme/site#21", "bbb222")
	if err != nil {
		t.Fatal(err)
	}
	if second != RevisionNoop {
		t.Fatalf("second outcome = %v, want RevisionNoop", second)
	}
	rows, err := ListApprovalsForEntity(tx, "pr", "acme/site#21")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2 (the no-op must not add a third)", len(rows))
	}
}

// TestDesignateRevisionNoHistoryIsNoop: an entity that never had a
// requirement gets none conjured by a bare revision push.
func TestDesignateRevisionNoHistoryIsNoop(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()

	out, _, err := DesignateRevision(tx, now, "pr", "acme/site#22", "aaa111")
	if err != nil {
		t.Fatal(err)
	}
	if out != RevisionNoop {
		t.Fatalf("outcome = %v, want RevisionNoop", out)
	}
	rows, err := ListApprovalsForEntity(tx, "pr", "acme/site#22")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Errorf("got %d rows, want 0: a push never conjures a requirement", len(rows))
	}
}

// TestGovernedRefsRoundTrip: what InsertGovernedRefs writes, GovernedRefsFor
// reads back in full, and re-running the same insert is a no-op rather than
// a conflict.
func TestGovernedRefsRoundTrip(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	refs := []GovernedRef{
		{Kind: "doc", ID: "doc:1", Revision: "3"},
		{Kind: "task", ID: "WL-1", Revision: "2"},
	}
	if err := InsertGovernedRefs(tx, now, nil, "pr", "acme/site#30", "sha1", refs); err != nil {
		t.Fatal(err)
	}
	// Re-insert of the same set must not error or duplicate.
	if err := InsertGovernedRefs(tx, now, nil, "pr", "acme/site#30", "sha1", refs); err != nil {
		t.Fatal(err)
	}

	got, err := GovernedRefsFor(tx, "pr", "acme/site#30", "sha1")
	if err != nil {
		t.Fatal(err)
	}
	want := []GovernedRef{
		{Kind: "doc", ID: "doc:1", Revision: "3"},
		{Kind: "task", ID: "WL-1", Revision: "2"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// TestDependentsOf: a referrer that recorded the reference at more than one
// of its own revisions surfaces once, and a referrer that named a different
// revision of the target than another referrer still counts.
func TestDependentsOf(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()

	if err := InsertGovernedRefs(tx, now, nil, "pr", "acme/site#40", "sha1",
		[]GovernedRef{{Kind: "doc", ID: "doc:5", Revision: "1"}}); err != nil {
		t.Fatal(err)
	}
	if err := InsertGovernedRefs(tx, now.Add(time.Minute), nil, "pr", "acme/site#40", "sha2",
		[]GovernedRef{{Kind: "doc", ID: "doc:5", Revision: "2"}}); err != nil {
		t.Fatal(err)
	}
	if err := InsertGovernedRefs(tx, now, nil, "task", "WL-9", "1",
		[]GovernedRef{{Kind: "doc", ID: "doc:5", Revision: "1"}}); err != nil {
		t.Fatal(err)
	}

	got, err := DependentsOf(tx, "doc", "doc:5")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d dependents, want 2 (one per referrer): %+v", len(got), got)
	}
	seen := map[string]bool{}
	for _, g := range got {
		seen[g.Kind+" "+g.ID] = true
	}
	if !seen["pr acme/site#40"] || !seen["task WL-9"] {
		t.Errorf("got %+v, want pr acme/site#40 and task WL-9, each once", got)
	}
}
