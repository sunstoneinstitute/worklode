package api_test

// inbox_test.go exercises GET /api/v1/inbox and its indicator (WL-REQ-347,
// WL-REQ-333) under web sessions. inbox_assemble_test.go holds inbox.go's
// package-internal pure-assembly tests.

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// ibCreateTask creates one task via store.CreateTask directly (so createdBy
// and assignee can be set beyond what the HTTP create endpoint accepts),
// inside a recorded event exactly like every other seeding helper here.
func ibCreateTask(t *testing.T, st *store.Store, extID string, now time.Time, projectID, title, createdBy, assignee string) *model.Task {
	t.Helper()
	var task *model.Task
	_, _, err := st.RecordEvent(context.Background(), "cli", extID, "task.create", nil,
		func(tx *sql.Tx, eventID int64) error {
			var err error
			task, err = store.CreateTask(tx, now, store.TaskInput{
				ProjectID: projectID, Title: title, Priority: "medium", Kind: "feature", CreatedBy: createdBy,
			}, eventID)
			if err != nil {
				return err
			}
			if assignee == "" {
				return nil
			}
			return store.AssignTask(tx, now, task.ID, assignee, eventID)
		})
	if err != nil {
		t.Fatalf("create task %s: %v", title, err)
	}
	return task
}

// getInboxAs reads GET /api/v1/inbox under a web session, "" for none.
func getInboxAs(t *testing.T, h http.Handler, session string) model.InboxResponse {
	t.Helper()
	rr := withSession(t, h, "GET", "/api/v1/inbox", session, "")
	var inbox model.InboxResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &inbox); rr.Code != http.StatusOK || err != nil {
		t.Fatalf("GET /api/v1/inbox = %d (%v), want 200; body %s", rr.Code, err, rr.Body)
	}
	return inbox
}

// inboxHasItems reads GET /api/v1/inbox/indicator, what the bell shows.
func inboxHasItems(t *testing.T, h http.Handler, session string) bool {
	t.Helper()
	rr := withSession(t, h, "GET", "/api/v1/inbox/indicator", session, "")
	var out model.InboxIndicator
	if err := json.Unmarshal(rr.Body.Bytes(), &out); rr.Code != http.StatusOK || err != nil {
		t.Fatalf("GET /api/v1/inbox/indicator = %d (%v), want 200; body %s", rr.Code, err, rr.Body)
	}
	return out.HasItems
}

// TestInbox seeds WL-REQ-347's spread — an assigned review, an unassigned
// review in a led project, an owned PR, an assigned task, a created task, and
// a neighbour's tasks — and checks a lead sees all six buckets, in the fixed
// order, each linking the item it holds.
func TestInbox(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	createProject(t, st, "alpha")
	if err := st.CreateActor(context.Background(), "zed", "human", "Zed", false); err != nil {
		t.Fatalf("create actor zed: %v", err)
	}

	now := time.Date(2026, 8, 1, 9, 0, 0, 0, time.UTC)
	st.SetNowFunc(func() time.Time { return now })

	iss.TokenClaims = map[string]any{
		"preferred_username": "grace", "name": "Grace", "aud": iss.ClientID,
		"groups": []string{"user"}, "githubUsername": "grace-gh",
	}
	graceSession := webLogin(t, h, "grace")

	iss.TokenClaims = map[string]any{
		"preferred_username": "bob", "name": "Bob", "aud": iss.ClientID,
		"groups": []string{"user"},
	}
	bobSession := webLogin(t, h, "bob")

	// grace leads alpha; bob and zed are plain members (AssignTask requires
	// an assignee be on the task project's crew). addedBy "" stores NULL —
	// no acting actor needed for the seed.
	seedEvent(t, st, "crew", func(tx *sql.Tx, eventID int64) error {
		if err := store.AddParticipant(tx, now, "alpha", "grace", "engineer", true, false, "", eventID); err != nil {
			return err
		}
		if err := store.AddParticipant(tx, now, "alpha", "bob", "engineer", false, false, "", eventID); err != nil {
			return err
		}
		return store.AddParticipant(tx, now, "alpha", "zed", "engineer", false, false, "", eventID)
	})

	// A review's project comes from its PR's task_id, resolved from HeadRef
	// (store.TaskIDFromRef) — so every review PR below carries a HeadRef
	// naming this task, the same correlation TestListInboxReviews uses.
	reviewCtx := ibCreateTask(t, st, "review-ctx", now, "alpha", "Review context", "zed", "")

	// Bucket 1: a review required of grace.
	seedEvent(t, st, "pr-assigned", func(tx *sql.Tx, eventID int64) error {
		if _, _, err := store.UpsertPR(tx, store.PullRequest{
			Repo: "acme/alpha", Number: 1, Title: "Assigned PR", State: "open",
			HeadRef: reviewCtx.ID + "-assigned", HeadSHA: "sha-assigned",
			URL: "https://github.com/acme/alpha/pull/1", OpenedAt: now, Author: "zed-gh",
		}, ""); err != nil {
			return err
		}
		actor := "grace"
		_, err := store.InsertAwaitingApproval(tx, now, "pr",
			store.PREntityID("acme/alpha", 1), "sha-assigned", "", nil, &actor, nil)
		return err
	})

	// Bucket 2: an open review with no required actor, in a project grace
	// leads.
	seedEvent(t, st, "pr-unassigned", func(tx *sql.Tx, eventID int64) error {
		if _, _, err := store.UpsertPR(tx, store.PullRequest{
			Repo: "acme/alpha", Number: 2, Title: "Unassigned PR", State: "open",
			HeadRef: reviewCtx.ID + "-unassigned", HeadSHA: "sha-unassigned",
			URL: "https://github.com/acme/alpha/pull/2", OpenedAt: now, Author: "zed-gh",
		}, ""); err != nil {
			return err
		}
		_, err := store.InsertAwaitingApproval(tx, now, "pr",
			store.PREntityID("acme/alpha", 2), "sha-unassigned", "", nil, nil, nil)
		return err
	})

	// Bucket 3: grace's own pull request, required of bob.
	seedEvent(t, st, "pr-owned", func(tx *sql.Tx, eventID int64) error {
		if _, _, err := store.UpsertPR(tx, store.PullRequest{
			Repo: "acme/alpha", Number: 3, Title: "Owned PR", State: "open",
			HeadRef: reviewCtx.ID + "-owned", HeadSHA: "sha-owned",
			URL: "https://github.com/acme/alpha/pull/3", OpenedAt: now, Author: "grace-gh",
		}, ""); err != nil {
			return err
		}
		actor := "bob"
		_, err := store.InsertAwaitingApproval(tx, now, "pr",
			store.PREntityID("acme/alpha", 3), "sha-owned", "", nil, &actor, nil)
		return err
	})

	assigned := ibCreateTask(t, st, "task-assigned", now, "alpha", "Assigned task", "zed", "grace")
	created := ibCreateTask(t, st, "task-created", now, "alpha", "Created task", "grace", "")
	neighbour := ibCreateTask(t, st, "task-neighbour", now, "alpha", "Neighbour task", "zed", "zed")

	var got []string
	for _, b := range getInboxAs(t, h, graceSession).Buckets {
		for _, it := range b.Items {
			got = append(got, b.Label+" | "+it.Text+" | "+it.Href+" | "+it.Project)
		}
	}
	taskLine := func(bucket string, task *model.Task) string {
		_, n, _ := strings.Cut(task.ID, "-")
		return bucket + " | " + task.ID + " " + string(task.Title) + " | /projects/alpha/feature/" + n + " | alpha"
	}
	want := []string{
		"Reviews assigned to you | Assigned PR | https://github.com/acme/alpha/pull/1 | alpha",
		"Unassigned reviews in projects you lead | Unassigned PR | https://github.com/acme/alpha/pull/2 | alpha",
		"Reviews you own | Owned PR | https://github.com/acme/alpha/pull/3 | alpha",
		taskLine("Work assigned to you", assigned),
		taskLine("Work you own", created),
		taskLine("Other in-progress work", reviewCtx),
		taskLine("Other in-progress work", neighbour),
	}
	if !slices.Equal(got, want) {
		t.Errorf("inbox = %q\nwant %q", got, want)
	}
	if !inboxHasItems(t, h, graceSession) {
		t.Error("the indicator says nothing waits on grace")
	}

	// bob is a plain member of alpha, not its lead: bucket 2 never reaches
	// him.
	for _, b := range getInboxAs(t, h, bobSession).Buckets {
		if b.Label == "Unassigned reviews in projects you lead" {
			t.Errorf("non-lead member sees the unassigned-review bucket: %+v", b)
		}
	}
}

// TestInboxSignedOut covers nobody signed in on an open instance: an empty
// list and no dot, because there is no actor to read for. Without the open
// setting the reads are refused.
func TestInboxSignedOut(t *testing.T) {
	t.Parallel()
	_, open, _ := newTestServer(t)
	if inbox := getInboxAs(t, open, ""); inbox.Buckets == nil || len(inbox.Buckets) != 0 {
		t.Errorf("signed-out inbox = %+v, want an empty list", inbox)
	}
	if inboxHasItems(t, open, "") {
		t.Error("signed-out indicator = true, want false")
	}
	_, gated, _ := newOIDCServer(t, api.Config{})
	for _, path := range []string{"/api/v1/inbox", "/api/v1/inbox/indicator"} {
		if rr := withSession(t, gated, "GET", path, "", ""); rr.Code != http.StatusUnauthorized {
			t.Errorf("GET %s with no session = %d, want 401", path, rr.Code)
		}
	}
}

// TestInboxIndicatorClearsOnceDecided: the bell shows its dot for one review
// awaiting the reader directly (WL-REQ-333), and loses it once they decide it.
func TestInboxIndicatorClearsOnceDecided(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})

	iss.TokenClaims = map[string]any{
		"preferred_username": "grace", "name": "Grace", "aud": iss.ClientID,
		"groups": []string{"user"},
	}
	session := webLogin(t, h, "grace")

	// No pull_requests row is needed: HasInboxItems' bucket 1 and
	// DecideApproval's self-approval check both degrade gracefully when the
	// PR row behind entity_id is absent (approvals.entity_id is free text,
	// no FK to pull_requests).
	actor := "grace"
	seedEvent(t, st, "inbox-dot-approval", func(tx *sql.Tx, _ int64) error {
		_, err := store.InsertAwaitingApproval(tx, st.Now(), "pr",
			store.PREntityID("acme/widgets", 3), "shainboxdot", "", nil, &actor, nil)
		return err
	})

	rows, err := st.ListAwaitingApprovals(context.Background())
	if err != nil {
		t.Fatalf("list awaiting approvals: %v", err)
	}
	var approvalID int64
	for _, row := range rows {
		if row.EntityID == store.PREntityID("acme/widgets", 3) {
			approvalID = row.ID
		}
	}
	if approvalID == 0 {
		t.Fatalf("seeded approval not found in the awaiting queue")
	}

	if !inboxHasItems(t, h, session) {
		t.Error("indicator = false for an actor with one review awaiting, want true")
	}

	decideRR := sessionAPI(t, h, session, "POST", "/api/v1/approvals/"+strconv.FormatInt(approvalID, 10)+"/decide",
		model.DecideApprovalInput{Verdict: "approve"})
	if decideRR.Code != http.StatusOK {
		t.Fatalf("decide approval status = %d, body %s", decideRR.Code, decideRR.Body.String())
	}

	if inboxHasItems(t, h, session) {
		t.Error("indicator = true after the review was decided, want false")
	}
}
