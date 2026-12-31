package hooks_test

import (
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/hooks"
	"github.com/sunstoneinstitute/worklode/internal/store"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// reviewed delivers a review of demoRepo#42 by login, about commit ("" leaves
// it out of the payload).
func reviewed(t *testing.T, e *env, delivery, login, verdict, commit string) {
	t.Helper()
	review := map[string]any{"user": map[string]any{"login": login}, "state": verdict, "submitted_at": "2026-07-19T11:00:00Z"}
	if commit != "" {
		review["commit_id"] = commit
	}
	body, err := json.Marshal(map[string]any{
		"action": "submitted", "repository": map[string]any{"full_name": demoRepo},
		"pull_request": map[string]any{"number": 42}, "review": review,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rr := deliverBody(t, e.h, "pull_request_review", delivery, body); rr.Code != 200 {
		t.Fatalf("review = %d: %s", rr.Code, rr.Body)
	}
}

// TestReviewAnswersOnlyForWhoWasAsked (WL-REQ-124): a sign-off somebody asked
// of a role or a person is given on GitHub only by an account Worklode knows,
// that holds the role or is that person, did not write the pull request, and
// reviewed the very commit. Any other review leaves it open.
func TestReviewAnswersOnlyForWhoWasAsked(t *testing.T) {
	t.Parallel()
	const role = "analysis-reviewers"
	for _, c := range []struct {
		name            string
		login, commit   string
		verdict         string
		role, actor     string
		state, resolver string
	}{
		{"an account Worklode does not know", "mallory", prHeadSHA, "approved", role, "", "awaiting", ""},
		{"an unknown account asks for changes", "mallory", prHeadSHA, "changes_requested", role, "", "awaiting", ""},
		{"somebody without the role", "carol", prHeadSHA, "approved", role, "", "awaiting", ""},
		{"a role held long ago", "olga", prHeadSHA, "approved", role, "", "awaiting", ""},
		{"the author", "alice", prHeadSHA, "approved", role, "", "awaiting", ""},
		{"another commit", "bob", syncHeadSHA, "approved", role, "", "awaiting", ""},
		{"no commit", "bob", "", "approved", role, "", "awaiting", ""},
		{"the role", "BOB", prHeadSHA, "approved", role, "", "approved", "bob-actor"},
		{"the role asks for changes", "bob", prHeadSHA, "changes_requested", role, "", "changes_requested", "bob-actor"},
		{"another person", "carol", prHeadSHA, "approved", "", "bob-actor", "awaiting", ""},
		{"nobody known for a person", "mallory", prHeadSHA, "approved", "", "bob-actor", "awaiting", ""},
		{"the person on another commit", "bob", syncHeadSHA, "approved", "", "bob-actor", "awaiting", ""},
		{"the person", "bob", prHeadSHA, "approved", "", "bob-actor", "approved", "bob-actor"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := hooks.NewMetrics(prometheus.NewRegistry())
			e := newEnvWithMetrics(t, m)
			taskID := e.seedTask(t)
			e.claimTask(t, taskID)
			for login, groups := range map[string][]string{"alice": {role}, "bob": {role}, "carol": {"editors"}, "olga": {role}} {
				if err := e.st.UpsertHumanActor(t.Context(), login+"-actor", login, false, login, "", groups); err != nil {
					t.Fatal(err)
				}
			}
			pr := store.PREntityID(demoRepo, 42)
			if err := e.st.Tx(t.Context(), func(tx *sql.Tx) error {
				if _, err := tx.Exec(`UPDATE actors SET groups_synced_at = now() - interval '3 days' WHERE id = 'olga-actor'`); err != nil {
					return err
				}
				_, err := store.InsertAwaitingApproval(tx, time.Now(), "pr", pr, prHeadSHA, "", text(c.role), text(c.actor), text("carol-actor"))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			deliverOK(t, e, "pull_request", "opened", "pull_request_opened.json")
			reviewed(t, e, "review", c.login, c.verdict, c.commit)

			state, _, by, _ := e.approvalRow(t, 42)
			if state != c.state || (by == nil) != (c.resolver == "") || by != nil && *by != c.resolver {
				t.Errorf("state %q, given by %v, want %q by %q", state, by, c.state, c.resolver)
			}
			action := "resolved"
			if c.resolver == "" {
				action = "left_open"
			}
			if n := testutil.ToFloat64(m.ApprovalsIngest().WithLabelValues(action)); n != 1 {
				t.Errorf("approvals_ingest{%s} = %v, want 1", action, n)
			}
		})
	}
}

func text(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// TestReviewOfTheRequestOfGitHub: the review GitHub itself opened with the pull
// request waits for the reviewer it names, at the commit the branch is at now,
// and its reviewer does not give the sign-off of a role beside it. A request on
// GitHub does not change whom somebody asked in Worklode.
func TestReviewOfTheRequestOfGitHub(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	taskID := e.seedTask(t)
	e.claimTask(t, taskID)
	e.seedReviewer(t, "bob-actor", "bob")
	e.seedReviewer(t, "carol-actor", "carol")
	deliverOK(t, e, "pull_request", "opened", "pull_request_opened.json")
	deliverOK(t, e, "pull_request", "pushed", "pull_request_synchronize.json")
	role := "analysis-reviewers"
	if err := e.st.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := store.InsertAwaitingApproval(tx, time.Now(), "pr", store.PREntityID(demoRepo, 42), prHeadSHA, "", &role, nil, text("carol-actor"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	deliverOK(t, e, "pull_request", "asked", "pull_request_review_requested.json")
	states := func(want string) {
		t.Helper()
		if got := e.rawQueryString(t, `SELECT string_agg(coalesce(required_role, '') || coalesce(required_actor, '') || ' ' || state || ' ' || coalesce(resolving_actor, ''), ', ' ORDER BY id) FROM approvals`); got != want {
			t.Errorf("approvals = %q, want %q", got, want)
		}
	}
	reviewed(t, e, "carol", "carol", "approved", syncHeadSHA)
	reviewed(t, e, "bob-old", "bob", "approved", prHeadSHA)
	states("bob-actor awaiting , analysis-reviewers awaiting ")
	reviewed(t, e, "bob", "bob", "approved", syncHeadSHA)
	states("bob-actor approved bob-actor, analysis-reviewers awaiting ")
}

// TestReviewNeverAnswersAnImpactQuestion (WL-REQ-124): whether an earlier
// approval still holds is a question for whoever gave it.
func TestReviewNeverAnswersAnImpactQuestion(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	taskID := e.seedTask(t)
	e.claimTask(t, taskID)
	e.seedReviewer(t, "bob-actor", "bob")
	deliverOK(t, e, "pull_request", "opened", "pull_request_opened.json")
	reviewed(t, e, "first", "bob", "approved", prHeadSHA)
	question := store.ImpactRevision(prHeadSHA, "acme/pipeline#12", "068c7fc0")
	if err := e.st.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO approvals (entity_kind, entity_id, subject_revision, review_kind, state, created_at)
			VALUES ('pr', $1, $2, 'impact', 'awaiting', now())`, store.PREntityID(demoRepo, 42), question)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for i, verdict := range []string{"approved", "changes_requested"} {
		reviewed(t, e, "again-"+string(rune('a'+i)), "bob", verdict, prHeadSHA)
	}
	if got := e.rawQueryString(t, `SELECT state FROM approvals WHERE subject_revision = $1`, question); got != "awaiting" {
		t.Errorf("the question = %q, want awaiting", got)
	}
}
