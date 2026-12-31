package hooks_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/hooks"
	"github.com/sunstoneinstitute/worklode/internal/model"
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
// request is given by any reviewer there, also by one it did not name, who does
// not give the sign-off of a role beside it. A request on GitHub does not
// change whom somebody asked in Worklode.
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
	states("bob-actor approved carol-actor, analysis-reviewers awaiting ")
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

// askedByHand files a sign-off of demoRepo#42 the way it was stored before
// such a row had a lane of its own: beside the pull request's own review.
func askedByHand(t *testing.T, e *env, revision, role string) {
	t.Helper()
	if err := e.st.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := store.InsertAwaitingApproval(tx, time.Now(), "pr", store.PREntityID(demoRepo, 42), revision, "", &role, nil, text("carol-actor"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// reviewRows are the review rows of demoRepo#42 as "own|asked commit state",
// oldest first.
func reviewRows(t *testing.T, e *env) string {
	t.Helper()
	return e.rawQueryString(t, `SELECT string_agg(CASE WHEN created_by IS NULL THEN 'own' ELSE 'asked' END
		|| ' ' || left(subject_revision, 6) || ' ' || state, ', ' ORDER BY id) FROM approvals`)
}

// TestPushMovesEveryOpenReview (WL-REQ-124): a push moves the pull request's
// own review and the sign-off somebody asked for beside it, so a review of the
// new commit answers both there, and so does a new request on GitHub after
// changes.
func TestPushMovesEveryOpenReview(t *testing.T) {
	t.Parallel()
	const role = "analysis-reviewers"
	m := hooks.NewMetrics(prometheus.NewRegistry())
	e := newEnvWithMetrics(t, m)
	taskID := e.seedTask(t)
	e.claimTask(t, taskID)
	for _, login := range []string{"bob", "carol"} {
		if err := e.st.UpsertHumanActor(t.Context(), login+"-actor", login, false, login, "", []string{role}); err != nil {
			t.Fatal(err)
		}
	}
	deliverOK(t, e, "pull_request", "opened", "pull_request_opened.json")
	askedByHand(t, e, "", role)
	want := func(want string) {
		t.Helper()
		if got := reviewRows(t, e); got != want {
			t.Errorf("reviews = %q, want %q", got, want)
		}
	}

	deliverOK(t, e, "pull_request", "pushed", "pull_request_synchronize.json")
	want("own abc999 awaiting, asked abc999 awaiting")
	if n := testutil.ToFloat64(m.ApprovalsIngest().WithLabelValues("rebound")); n != 1 {
		t.Errorf("approvals_ingest{rebound} = %v, want one per push", n)
	}
	reviewed(t, e, "changes", "bob", "changes_requested", syncHeadSHA)
	want("own abc999 changes_requested, asked abc999 changes_requested")
	deliverOK(t, e, "pull_request", "asked-again", "pull_request_review_requested.json")
	want("own abc999 awaiting, asked abc999 awaiting")
	reviewed(t, e, "of-the-new-commit", "bob", "approved", syncHeadSHA)
	want("own abc999 approved, asked abc999 approved")

	// Both were given, so both are asked again at the next commit.
	deliverOK(t, e, "pull_request", "pushed-again", "pull_request_synchronize_second.json")
	if got := e.rawQueryString(t, `SELECT string_agg(coalesce(created_by, 'nobody'), ', ' ORDER BY created_by NULLS FIRST)
		FROM approvals WHERE state = 'awaiting' AND subject_revision = $1`, syncHeadSHA2); got != "nobody, carol-actor" {
		t.Errorf("asked at the next commit by %q, want nobody, carol-actor", got)
	}
}

// TestEveryoneAskedByHandAnswersAlone: sign-offs asked for by hand of several
// people move with a push and are answered by each of them. Changes one asked
// for stay asked for when GitHub asks another one again, and cannot be
// withdrawn on the commit they were asked for on, only on a newer one
// (WL-REQ-1607).
func TestEveryoneAskedByHandAnswersAlone(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	taskID := e.seedTask(t)
	e.claimTask(t, taskID)
	for login, group := range map[string]string{"bob": "analysis-reviewers", "carol": "editors"} {
		if err := e.st.UpsertHumanActor(t.Context(), login+"-actor", login, false, login, "", []string{group}); err != nil {
			t.Fatal(err)
		}
	}
	deliverOK(t, e, "pull_request", "opened", "pull_request_opened.json")
	asked := map[string]int64{}
	for _, role := range []string{"editors", "analysis-reviewers"} {
		if err := e.st.Tx(t.Context(), func(tx *sql.Tx) error {
			a, _, err := store.RequireByHand(tx, time.Now(), model.RequireApprovalInput{EntityKind: "pr", EntityID: store.PREntityID(demoRepo, 42), Role: role}, "carol-actor")
			if err == nil {
				asked[role] = a.ID
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	withdraw := func(id int64) error {
		return e.st.Tx(t.Context(), func(tx *sql.Tx) error {
			event, err := store.InsertEventTx(tx, time.Now(), "cli", "approval.withdrawn", map[string]any{})
			if err != nil {
				return err
			}
			_, err = store.WithdrawSignOff(tx, store.WithdrawInput{ApprovalID: id, ActorID: "carol-actor", Reason: "done", Now: time.Now(), EventID: event})
			return err
		})
	}
	want := func(want string) {
		t.Helper()
		if got := reviewRows(t, e); got != want {
			t.Errorf("reviews = %q, want %q", got, want)
		}
	}

	reviewed(t, e, "bob-first", "bob", "changes_requested", prHeadSHA)
	reviewed(t, e, "carol-first", "carol", "changes_requested", prHeadSHA)
	head := prHeadSHA[:6]
	want("own " + head + " changes_requested, asked " + head + " changes_requested, asked " + head + " changes_requested")
	deliverOK(t, e, "pull_request", "bob-again", "pull_request_review_requested.json")
	want("own " + head + " awaiting, asked " + head + " changes_requested, asked " + head + " awaiting")
	if err := withdraw(asked["editors"]); !errors.Is(err, store.ErrProcess) || !strings.Contains(err.Error(), "A new commit asks for this sign-off again") {
		t.Errorf("withdraw on the commit changes were asked for on = %v", err)
	}

	deliverOK(t, e, "pull_request", "pushed", "pull_request_synchronize.json")
	want("own abc999 awaiting, asked abc999 changes_requested, asked abc999 awaiting")
	reviewed(t, e, "bob-second", "bob", "changes_requested", syncHeadSHA)
	if err := withdraw(asked["analysis-reviewers"]); !errors.Is(err, store.ErrProcess) {
		t.Errorf("withdraw what bob answered on the new commit = %v", err)
	}
	if err := withdraw(asked["editors"]); err != nil {
		t.Errorf("withdraw what carol has not answered on the new commit: %v", err)
	}
	want("own abc999 changes_requested, asked abc999 changes_requested")
	deliverOK(t, e, "pull_request", "pushed-again", "pull_request_synchronize_second.json")
	reviewed(t, e, "bob-third", "bob", "changes_requested", syncHeadSHA2)
	if err := withdraw(asked["analysis-reviewers"]); !errors.Is(err, store.ErrProcess) {
		t.Errorf("withdraw what bob answered again = %v", err)
	}
}

// TestReviewOfAnotherCommit (WL-REQ-124): a pull request's own review that an
// earlier push left behind is approved at the head when that is what was
// reviewed. In an investigation a review of any other commit approves nothing;
// everywhere else it goes on answering the review that is open.
func TestReviewOfAnotherCommit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, verdict, commit, want, investigation string }{
		{"the new head", "approved", syncHeadSHA, "own abc999 approved", "own abc999 approved"},
		{"a commit that is not the head", "approved", syncHeadSHA2, "own abc123 approved", "own abc123 awaiting"},
		{"changes on another commit", "changes_requested", syncHeadSHA2, "own abc123 changes_requested", "own abc123 changes_requested"},
		{"no commit named", "approved", "", "own abc123 approved", "own abc123 approved"},
	} {
		for _, stages := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, stages %v", c.name, stages), func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				taskID := e.seedTask(t)
				e.claimTask(t, taskID)
				e.seedReviewer(t, "bob-actor", "bob")
				deliverOK(t, e, "pull_request", "opened", "pull_request_opened.json")
				if err := e.st.Tx(t.Context(), func(tx *sql.Tx) error {
					if stages {
						if _, err := tx.Exec(`UPDATE projects SET approval_flow_name = 'story', approval_flow_rev = 'r1', approval_flow =
							'{"flow": {"name": "story", "milestones": [{"title": "Report", "deliverables": [{"name": "Report", "stage": "report"}]}]}}'`); err != nil {
							return err
						}
					}
					_, err := tx.Exec(`UPDATE github_pull_requests SET head_sha = $1`, syncHeadSHA)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				reviewed(t, e, "review", "bob", c.verdict, c.commit)
				want := c.want
				if stages {
					want = c.investigation
				}
				if got := reviewRows(t, e); got != want {
					t.Errorf("reviews = %q, want %q", got, want)
				}
			})
		}
	}
}
