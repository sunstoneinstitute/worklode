package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

const gateMain = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

// gateTx runs f in a transaction with an event to name.
func gateTx(t *testing.T, s *Store, f func(tx *sql.Tx, eventID int64) error) error {
	t.Helper()
	_, _, err := s.RecordEvent(t.Context(), "system", nextExt(t), "review.test", nil, f)
	return err
}

// gateReviews does the work the reviews of gated changes need and names it.
func gateReviews(t *testing.T, s *Store) string {
	t.Helper()
	work, err := s.GateReviewWork(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var did []string
	for _, w := range work {
		if err := gateTx(t, s, func(tx *sql.Tx, eventID int64) error {
			switch {
			case w.Open != nil:
				did = append(did, "open")
				return OpenGateReview(tx, taskTestNow, w.Open, eventID)
			case w.Refresh != nil:
				did = append(did, "refresh")
				return RefreshGateReview(tx, w.Refresh.Review.ID)
			case w.Adopt != nil:
				did = append(did, "adopt")
				return AdoptGateReview(tx, taskTestNow, w.Adopt.ID, eventID)
			}
			did = append(did, "close")
			return CloseReview(tx, taskTestNow, w.Close.ID, "finished", eventID)
		}); err != nil {
			t.Fatal(err)
		}
	}
	return strings.Join(did, " ")
}

func openReviews(t *testing.T, s *Store) []model.Review {
	t.Helper()
	list, err := s.ListReviews(t.Context(), model.ReviewListParams{Open: true})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func wantWork(t *testing.T, s *Store, when, want string) {
	t.Helper()
	if got := gateReviews(t, s); got != want {
		t.Errorf("%s: did %q, want %q", when, got, want)
	}
	if got := gateReviews(t, s); got != "" {
		t.Errorf("%s: did %q again", when, got)
	}
}

// TestGateReviewWork: each open change has one open review at its newest commit
// from the first delivery to the merge (WL-REQ-1777).
func TestGateReviewWork(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	h := prHead(gateRepo, 1, headA)
	putPR(t, s, "", h, func(pr *PullRequest) { pr.HeadSHA = "" })
	wantWork(t, s, "a pull request with no known head", "")
	putPR(t, s, "", h)
	wantWork(t, s, "a pull request with no task", "open")
	r := openReviews(t, s)[0]
	if r.PRRepo != h.Repo || r.PRNumber != h.Number || r.OpenedBy != GateActorID || r.BaseRef != headA || len(r.Reviewers) != 0 {
		t.Fatalf("review = %+v", r)
	}
	if err := gateTx(t, s, func(tx *sql.Tx, id int64) error {
		return OpenGateReview(tx, taskTestNow, &GateChange{PR: h, Open: []GatePull{{ReviewPull: model.ReviewPull{ReviewHead: h}}}}, id)
	}); !errors.Is(err, ErrReviewOpen) {
		t.Errorf("a second review of it: err = %v, want ErrReviewOpen", err)
	}

	// A push moves it, and a verdict on the old commit no longer shows.
	if _, err := castRound(t, s, r.ID, verdict("changes_requested", h), theBot()); err != nil {
		t.Fatal(err)
	}
	h.HeadSHA = headB
	putPR(t, s, "", h)
	wantWork(t, s, "a push", "refresh")
	if r = openReviews(t, s)[0]; r.BaseRef != headB || r.State != "open" {
		t.Errorf("after the push: at %s, %s", r.BaseRef, r.State)
	}

	// The pull request turns out to belong to a task: its review goes along.
	task := gateTask(t, s)
	putPR(t, s, task, h)
	wantWork(t, s, "it got a task", "adopt")
	if list := openReviews(t, s); len(list) != 1 || list[0].ID != r.ID || list[0].Task != task || list[0].PRRepo != "" {
		t.Errorf("after it got a task: %+v", list)
	}

	// The author opens the review of the task, which takes this one over.
	got, err := openChangeReview(t, s, model.OpenReviewInput{Task: task, BaseRef: headB, Reason: "why"}, "x")
	if err != nil || got.ID != r.ID || got.OpenedBy != "x" || len(got.Reviewers) == 0 || got.Reason != "why" {
		t.Errorf("the author opens it: %+v, %v", got, err)
	}
	if _, err := openChangeReview(t, s, model.OpenReviewInput{Task: task, BaseRef: headB}, "x"); !errors.Is(err, ErrReviewOpen) {
		t.Errorf("the author opens it twice: err = %v, want ErrReviewOpen", err)
	}

	putPR(t, s, task, h, func(pr *PullRequest) { pr.State = "merged" })
	if _, err := s.db.Exec(`UPDATE tasks SET state = 'merged' WHERE id = $1`, task); err != nil {
		t.Fatal(err)
	}
	wantWork(t, s, "merged", "close")
	if list := openReviews(t, s); len(list) != 0 {
		t.Errorf("open after the merge: %+v", list)
	}
}

// TestGateReviewLeftBehind: a review of a pull request whose task has a review of its
// own closes, but not while a change request in it is open.
func TestGateReviewLeftBehind(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	id, task, h := gateReview(t, s)
	other := prHead(gateRepo2, 5, headC)
	putPR(t, s, "", other)
	wantWork(t, s, "another pull request", "open")
	i := slices.IndexFunc(openReviews(t, s), func(r model.Review) bool { return r.PRRepo == gateRepo2 })
	side := openReviews(t, s)[i].ID
	in := verdict("changes_requested", other)
	in.Threads = []model.OpenThreadInput{{Anchor: changeAnchor("p.go", 1), Intent: "change_request", Body: "no"}}
	in.Threads[0].Anchor.Repo = gateRepo2
	r, err := castRound(t, s, side, in, theBot())
	if err != nil {
		t.Fatal(err)
	}
	putPR(t, s, task, other)
	wantWork(t, s, "it joined the task", "refresh") // the task's review is held now
	if _, err := castRound(t, s, id, verdict("approved", h, other), theBot()); err != nil {
		t.Fatal(err)
	}
	if got := gateState(t, s, id); got != "rejected" {
		t.Errorf("with a change request open in the other review: %s, want rejected", got)
	}
	if _, err := s.db.Exec(`UPDATE review_threads SET status = 'resolved' WHERE id = $1`, r.Threads[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := gateReviews(t, s); !strings.HasPrefix(got, "adopt") {
		t.Errorf("after it was resolved: did %q, want it adopted", got)
	}
	if list := openReviews(t, s); len(list) != 1 || list[0].ID != id || gateState(t, s, id) != "approved" {
		t.Errorf("reviews left = %+v", list)
	}
}

// changeRequest is an open change request on repo.
func changeRequest(repo string) model.OpenThreadInput {
	a := changeAnchor("p.go", 1)
	a.Repo = repo
	return model.OpenThreadInput{Anchor: a, Intent: "change_request", Body: "no"}
}

func wantGate(t *testing.T, s *Store, id int64, when, state, summary string) {
	t.Helper()
	r, err := s.GetReview(t.Context(), id)
	if err != nil || r.Gate == nil {
		t.Fatalf("%s: review %d = %+v, %v", when, id, r, err)
	}
	if r.Gate.State != state || !strings.Contains(r.Gate.Summary, summary) {
		t.Errorf("%s: gate = %s %q, want %s %q", when, r.Gate.State, r.Gate.Summary, state, summary)
	}
}

// closed is what closing a pull request without merging it does to its row.
func closed(pr *PullRequest) { pr.State = "closed" }

func mayResolve(t *testing.T, s *Store, thread int64, by Reviewer) error {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	return CheckThreadResolver(tx, thread, by)
}

// TestGateReviewReopened: closing a pull request and opening it again changes
// nothing about what was decided and asked for (WL-REQ-1777).
func TestGateReviewReopened(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	h := prHead(gateRepo, 1, headA)
	putPR(t, s, "", h)
	wantWork(t, s, "new", "open")
	id := openReviews(t, s)[0].ID
	in := verdict("changes_requested", h)
	in.Threads = []model.OpenThreadInput{changeRequest(gateRepo)}
	r, err := castRound(t, s, id, in, person("a"))
	if err != nil {
		t.Fatal(err)
	}
	thread := r.Threads[0].ID

	putPR(t, s, "", h, closed)
	wantWork(t, s, "closed", "close")
	if err := mayResolve(t, s, thread, Reviewer{Actor: "x"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("the author resolves it while the review is closed: err = %v, want ErrForbidden", err)
	}
	putPR(t, s, "", h)
	wantWork(t, s, "open again", "open")
	if list := openReviews(t, s); len(list) != 1 || list[0].ID != id || list[0].State != "changes_requested" || list[0].ClosedAt != nil {
		t.Fatalf("open again: %+v, want review %d", list, id)
	}
	approve := verdict("approved", h)
	if _, err := castRound(t, s, id, approve, theBot()); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("the agent approves over the change request: err = %v, want ErrInvalidInput", err)
	}
	approve.Resolve = []int64{thread}
	if _, err := castRound(t, s, id, approve, theBot()); !errors.Is(err, ErrForbidden) {
		t.Errorf("the agent resolves the change request: err = %v, want ErrForbidden", err)
	}
	if _, err := s.db.Exec(`UPDATE review_threads SET status = 'resolved' WHERE id = $1`, thread); err != nil {
		t.Fatal(err)
	}
	if _, err := castRound(t, s, id, verdict("approved", h), theBot()); err != nil {
		t.Fatal(err)
	}
	wantGate(t, s, id, "the agent approves the same commit", "rejected", "a ")

	// The same with a push while it is closed.
	putPR(t, s, "", h, closed)
	wantWork(t, s, "closed again", "close")
	h.HeadSHA = headB
	putPR(t, s, "", h)
	wantWork(t, s, "open again with a push", "open")
	if list := openReviews(t, s); len(list) != 1 || list[0].ID != id || list[0].BaseRef != headB {
		t.Fatalf("open again with a push: %+v", list)
	}
	if _, err := castRound(t, s, id, verdict("approved", h), theBot()); err != nil {
		t.Fatal(err)
	}
	wantGate(t, s, id, "the agent approves the next commit", "needs_person", "a asked for changes earlier")
	if _, err := castRound(t, s, id, verdict("approved", h), person("b")); err != nil {
		t.Fatal(err)
	}
	wantGate(t, s, id, "another person approves", "approved", "b")
}

// TestGateRejectionFollowsPull: what a person decided and asked for goes with the
// pull request into the review of the task it turns out to belong to.
func TestGateRejectionFollowsPull(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	id, task, h := gateReview(t, s)
	other := prHead(gateRepo2, 5, headC)
	putPR(t, s, "", other)
	wantWork(t, s, "another pull request", "open")
	i := slices.IndexFunc(openReviews(t, s), func(r model.Review) bool { return r.PRRepo == gateRepo2 })
	side := openReviews(t, s)[i].ID
	in := verdict("changes_requested", other)
	in.Threads = []model.OpenThreadInput{changeRequest(gateRepo2)}
	r, err := castRound(t, s, side, in, person("a"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE review_rounds SET submitted_at = submitted_at - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	putPR(t, s, "", other, closed)
	wantWork(t, s, "it closed", "close")

	// It opens again as part of the task, whose own review goes on.
	putPR(t, s, task, other)
	gateReviews(t, s)
	if list := openReviews(t, s); len(list) != 1 || list[0].ID != id {
		t.Fatalf("open reviews = %+v, want %d alone", list, id)
	}
	if _, err := castRound(t, s, id, verdict("approved", h, other), theBot()); err != nil {
		t.Fatal(err)
	}
	wantGate(t, s, id, "it joined the task", "rejected", fmt.Sprintf("1 change request is open, see review %d", side))
	if err := mayResolve(t, s, r.Threads[0].ID, Reviewer{Actor: "x"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("the author resolves it: err = %v, want ErrForbidden", err)
	}
	if _, err := s.db.Exec(`UPDATE review_threads SET status = 'resolved' WHERE id = $1`, r.Threads[0].ID); err != nil {
		t.Fatal(err)
	}
	wantGate(t, s, id, "nothing is asked for any more", "needs_person", "a asked for changes earlier")
	if list, err := s.WaitingReviews(t.Context(), model.ReviewListParams{}, "b", true); err != nil || len(list) != 1 {
		t.Errorf("waiting for a person: %+v, %v", list, err)
	}
	if _, err := castRound(t, s, id, verdict("approved", h, other), person("a")); err != nil {
		t.Fatal(err)
	}
	wantGate(t, s, id, "the person approves", "approved", "a")
}

// TestGateTaskReviewReopened: the review of a task that landed goes on when one of
// its pull requests opens again, and not for a pull request it never saw.
func TestGateTaskReviewReopened(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	id, task, h := gateReview(t, s)
	if _, err := castRound(t, s, id, verdict("changes_requested", h), person("a")); err != nil {
		t.Fatal(err)
	}
	putPR(t, s, task, h, closed)
	if _, err := s.db.Exec(`UPDATE tasks SET state = 'merged' WHERE id = $1`, task); err != nil {
		t.Fatal(err)
	}
	wantWork(t, s, "closed", "close")
	putPR(t, s, task, h)
	wantWork(t, s, "open again", "open")
	if list := openReviews(t, s); len(list) != 1 || list[0].ID != id || list[0].State != "changes_requested" {
		t.Fatalf("open again: %+v, want review %d", list, id)
	}
	putPR(t, s, task, h, closed)
	wantWork(t, s, "closed again", "close")
	putPR(t, s, task, prHead(gateRepo, 2, headB))
	wantWork(t, s, "more work on the task", "open")
	if list := openReviews(t, s); len(list) != 1 || list[0].ID == id || list[0].Gate.State != "missing" {
		t.Errorf("more work on the task: %+v, want a new review", list)
	}
}

// TestGateRequestWithoutVerdict: a change request a person wrote without a verdict
// holds the pull request it is about after the task was abandoned and taken up
// again, in the review it was in or in a new one, and no later pull request.
func TestGateRequestWithoutVerdict(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	id, task, h := gateReview(t, s)
	opened := func(at time.Time) func(*PullRequest) { return func(pr *PullRequest) { pr.OpenedAt = at } }
	if _, err := s.db.Exec(`UPDATE github_pull_requests SET opened_at = $1`, taskTestNow.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := openThread(t, s, id, changeRequest("a"), "b"); err != nil { // the short name of o/a
		t.Fatal(err)
	}
	state := func(to string) {
		t.Helper()
		if _, err := s.db.Exec(`UPDATE tasks SET state = $2 WHERE id = $1`, task, to); err != nil {
			t.Fatal(err)
		}
	}
	abandon := func() {
		t.Helper()
		putPR(t, s, task, h, closed)
		state("abandoned")
		wantWork(t, s, "abandoned", "close")
		state("in_progress")
	}

	abandon()
	putPR(t, s, task, prHead(gateRepo, 2, headB), opened(taskTestNow.Add(time.Hour)))
	wantWork(t, s, "another pull request of the task", "open")
	if list := openReviews(t, s); len(list) != 1 || list[0].ID == id || list[0].Gate.State != "missing" {
		t.Fatalf("another pull request of the task: %+v, want a new review that waits", list)
	}
	putPR(t, s, task, prHead(gateRepo, 2, headB), closed)
	abandon()

	putPR(t, s, task, h)
	wantWork(t, s, "open again", "open")
	if list := openReviews(t, s); len(list) != 1 || list[0].ID != id || list[0].Gate.State != "rejected" {
		t.Fatalf("open again: %+v, want review %d rejected", list, id)
	}

	// The author is faster than Worklode and opens a review of their own.
	abandon()
	putPR(t, s, task, h)
	r, err := openChangeReview(t, s, model.OpenReviewInput{Task: task, BaseRef: headA, Reason: "again"}, "x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := castRound(t, s, r.ID, verdict("approved", h), theBot()); err != nil {
		t.Fatal(err)
	}
	wantGate(t, s, r.ID, "in a review of the author's", "rejected", fmt.Sprintf("1 change request is open, see review %d", id))
}

// TestThreadResolverOnClosedPull: a person who holds the task's lease does not
// settle a change request on their pull request while that is closed, also when the
// review began before Worklode knew the task.
func TestThreadResolverOnClosedPull(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	_, task, _ := gateReview(t, s)
	other := prHead(gateRepo2, 5, headC)
	putPR(t, s, "", other)
	wantWork(t, s, "a pull request with no task", "open")
	i := slices.IndexFunc(openReviews(t, s), func(r model.Review) bool { return r.PRRepo == gateRepo2 })
	th, err := openThread(t, s, openReviews(t, s)[i].ID, changeRequest(gateRepo2), "b")
	if err != nil {
		t.Fatal(err)
	}
	putPR(t, s, task, other)
	if _, err := s.db.Exec(`UPDATE leases SET actor_id = 'a' WHERE task_id = $1`, task); err != nil {
		t.Fatal(err)
	}
	if err := mayResolve(t, s, th.ID, person("a")); !errors.Is(err, ErrForbidden) {
		t.Errorf("while it is open: err = %v, want ErrForbidden", err)
	}
	putPR(t, s, task, other, closed)
	if err := mayResolve(t, s, th.ID, person("a")); !errors.Is(err, ErrForbidden) {
		t.Errorf("while it is closed: err = %v, want ErrForbidden", err)
	}
	if err := mayResolve(t, s, th.ID, person("b")); err != nil {
		t.Errorf("who asked: %v", err)
	}
}

// TestOpenReviewsStayListed: a change review stays in the open list whatever was
// decided, until it closes (WL-REQ-1324).
func TestOpenReviewsStayListed(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	id, task, h := gateReview(t, s)
	listed := func(when, state string) {
		t.Helper()
		if list := openReviews(t, s); len(list) != 1 || list[0].ID != id || list[0].State != state {
			t.Errorf("%s: listed %+v, want review %d %s", when, list, id, state)
		}
	}
	listed("new", "open")
	if _, err := castRound(t, s, id, verdict("changes_requested", h), theBot()); err != nil {
		t.Fatal(err)
	}
	listed("rejected", "changes_requested")
	if _, err := castRound(t, s, id, verdict("approved", h), person("a")); err != nil {
		t.Fatal(err)
	}
	listed("approved", "approved")
	putPR(t, s, task, h, func(pr *PullRequest) { pr.State = "closed" })
	if _, err := s.db.Exec(`UPDATE tasks SET state = 'merged' WHERE id = $1`, task); err != nil {
		t.Fatal(err)
	}
	gateReviews(t, s)
	if list := openReviews(t, s); len(list) != 0 {
		t.Errorf("listed after it closed: %+v", list)
	}
}

// dueStatuses shows the due statuses as "repo@sha state: description", posted.
func dueStatuses(t *testing.T, s *Store) []string {
	t.Helper()
	due, _, err := s.DueGateStatuses(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, g := range due {
		out = append(out, fmt.Sprintf("%s@%.1s %s: %s", g.Repo, g.SHA, g.State, g.Description))
		if err := s.RecordGateStatus(t.Context(), g); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func wantDue(t *testing.T, s *Store, when string, want ...string) {
	t.Helper()
	if got := dueStatuses(t, s); !slices.Equal(got, want) {
		t.Errorf("%s: due\n  %q, want\n  %q", when, got, want)
	}
	if got := dueStatuses(t, s); len(got) != 0 {
		t.Errorf("%s: due again %q", when, got)
	}
}

// TestDueGateStatuses: every head of an open pull request has one status, the worst
// of what the pull requests at it say, until the gate lets go of it.
func TestDueGateStatuses(t *testing.T) {
	s := reviewGateFixture(t, "off")
	h := prHead(gateRepo, 1, headA)
	putPR(t, s, "", h)
	wantDue(t, s, "gate off")
	setGate(t, s, "enforce")
	gateReviews(t, s)
	id := openReviews(t, s)[0].ID
	wantDue(t, s, "gate on", "o/a@a pending: Waits for a review by bot")
	if _, err := castRound(t, s, id, verdict("approved", h), theBot()); err != nil {
		t.Fatal(err)
	}
	due, counts, err := s.DueGateStatuses(t.Context())
	if err != nil || len(due) != 1 || due[0].Shown != "pending" || !slices.Equal(due[0].Stands, []model.ReviewHead{h}) || counts["approved"] != 1 {
		t.Fatalf("approved: due = %+v, counts = %v, %v", due, counts, err)
	}
	wantDue(t, s, "approved", "o/a@a success: Approved by bot")

	// Another pull request at the same commit takes the success away.
	twin := prHead(gateRepo, 2, headA)
	twin.BaseRef = "release"
	putPR(t, s, "", twin)
	wantDue(t, s, "a second pull request at the commit", "o/a@a pending: Waits for a review by bot")
	putPR(t, s, "", twin, func(pr *PullRequest) { pr.State = "closed" })
	wantDue(t, s, "it closed", "o/a@a success: Approved by bot")

	// What GitHub shows is unknown while a post is on its way.
	if err := s.ForgetGateStatus(t.Context(), GateStatus{Repo: gateRepo, SHA: headA}); err != nil {
		t.Fatal(err)
	}
	wantDue(t, s, "a lost answer", "o/a@a success: Approved by bot")

	setGate(t, s, "advisory")
	wantDue(t, s, "advisory", "o/a@a success: Advisory: Approved by bot")
	h.HeadSHA = headB
	putPR(t, s, "", h)
	wantDue(t, s, "advisory after a push", "o/a@b success: Advisory: Changed since its last review")
	setGate(t, s, "enforce")
	wantDue(t, s, "enforced again", "o/a@b pending: Changed since its last review")

	// Turned off, it lets go of what is held, also when nobody knows what GitHub shows,
	// and of a pull request that opens again later.
	putPR(t, s, "", prHead(gateRepo, 3, headC))
	wantDue(t, s, "one more", "o/a@c pending: Waits for a review by bot")
	if err := s.ForgetGateStatus(t.Context(), GateStatus{Repo: gateRepo, SHA: headB}); err != nil {
		t.Fatal(err)
	}
	putPR(t, s, "", prHead(gateRepo, 3, headC), func(pr *PullRequest) { pr.State = "closed" })
	setGate(t, s, "off")
	wantDue(t, s, "gate off again", "o/a@b success: Review not required")
	putPR(t, s, "", prHead(gateRepo, 3, headC))
	wantDue(t, s, "reopened with the gate off", "o/a@c success: Review not required")
}

func queueEntryAt(t *testing.T, s *Store, head, base string, pr int64) {
	t.Helper()
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		return RecordMergeGroup(tx, MergeGroup{Repo: gateRepo, HeadSHA: head, BaseSHA: base, PRNumber: pr}, taskTestNow, false)
	}); err != nil {
		t.Fatal(err)
	}
}

// TestDueQueueStatuses: a merge queue entry is as good as the worst pull request it
// would merge, and rests on GitHub where nothing stored says what it starts from.
func TestDueQueueStatuses(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := AppendMainCommit(tx, gateRepo, gateMain, taskTestNow)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	one, two := prHead(gateRepo, 1, headA), prHead(gateRepo, 2, headB)
	putPR(t, s, "", one)
	putPR(t, s, "", two)
	gateReviews(t, s)
	for _, r := range openReviews(t, s) {
		if r.PRNumber == 2 {
			if _, err := castRound(t, s, r.ID, verdict("approved", two), theBot()); err != nil {
				t.Fatal(err)
			}
		}
	}
	first, second, lone, stray := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40), strings.Repeat("4", 40)
	queueEntryAt(t, s, first, gateMain, 1)
	queueEntryAt(t, s, second, first, 2)
	queueEntryAt(t, s, lone, strings.Repeat("9", 40), 2)
	queueEntryAt(t, s, stray, gateMain, 77)
	due, _, err := s.DueGateStatuses(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	at := func(sha string) GateStatus {
		t.Helper()
		i := slices.IndexFunc(due, func(g GateStatus) bool { return g.SHA == sha })
		if i < 0 {
			t.Fatalf("nothing due at %s", sha)
		}
		return due[i]
	}
	if g := at(first); g.State != "pending" || g.Description != "o/a#1: Waits for a review by bot" {
		t.Errorf("the entry of an unreviewed pull request = %+v", g)
	}
	if g := at(second); g.State != "pending" || !strings.HasPrefix(g.Description, "Behind a pull request that may not merge. o/a#1") {
		t.Errorf("the entry behind it = %+v", g)
	}
	if g := at(lone); g.State != "success" || g.On != strings.Repeat("9", 40) || !slices.Equal(g.Stands, []model.ReviewHead{two}) {
		t.Errorf("an entry on an unknown commit = %+v, want it to rest on GitHub", g)
	}
	if g := at(stray); g.State != "pending" {
		t.Errorf("the entry of an unknown pull request = %+v", g)
	}
	putPR(t, s, "", prHead(gateRepo, 77, strings.Repeat("7", 40)))
	if due, _, err = s.DueGateStatuses(t.Context()); err != nil {
		t.Fatal(err)
	}
	if g := at(stray); g.State != "failure" || !strings.Contains(g.Description, "does not know") {
		t.Errorf("an entry of nobody knows which commit = %+v", g)
	}

	// The commit an entry was built from decides, not the head of today.
	two.HeadSHA = headC
	putPR(t, s, "", two)
	if due, _, err = s.DueGateStatuses(t.Context()); err != nil {
		t.Fatal(err)
	}
	if g := at(lone); g.State != "failure" || !strings.Contains(g.Description, "other commits") {
		t.Errorf("an entry of an older head = %+v", g)
	}
}

// TestGateLandings: an approved pull request is landed once its statuses are out,
// tried again when that is due, and taken back when the approval goes.
func TestGateLandings(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	now := taskTestNow
	s.SetNowFunc(func() time.Time { return now })
	id, task, h := gateReview(t, s)
	want := func(when string, land, undo int) (l GateLanding) {
		t.Helper()
		gotLand, gotUndo, err := s.DueGateLandings(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(gotLand) != land || len(gotUndo) != undo {
			t.Errorf("%s: land %+v, undo %+v, want %d and %d", when, gotLand, gotUndo, land, undo)
		}
		if len(gotLand) > 0 {
			return gotLand[0]
		}
		if len(gotUndo) > 0 {
			return gotUndo[0]
		}
		return GateLanding{}
	}
	request := func(l GateLanding, op string) error {
		return s.Tx(t.Context(), func(tx *sql.Tx) error { return RequestLanding(tx, now, l, op) })
	}
	want("no verdict", 0, 0)
	if _, err := castRound(t, s, id, verdict("approved", h), theBot()); err != nil {
		t.Fatal(err)
	}
	want("no status posted", 0, 0)
	dueStatuses(t, s)
	want("no deploy order status posted", 0, 0)
	held := MergeStatus{Repo: gateRepo, SHA: headA, WaitsFor: "HD-9"}
	if err := s.RecordMergeStatus(t.Context(), held); err != nil {
		t.Fatal(err)
	}
	want("held by the deploy order", 0, 0)
	held.WaitsFor = ""
	if err := s.RecordMergeStatus(t.Context(), held); err != nil {
		t.Fatal(err)
	}
	l := want("ready", 1, 0)
	if l.Task != task || l.HeadSHA != headA || l.BaseRef != "main" || l.Failures != 0 {
		t.Errorf("landing = %+v", l)
	}
	if err := request(l, "auto_merge"); err != nil {
		t.Fatal(err)
	}
	want("asked for", 0, 0)
	now = now.Add(landingUnknownFor)
	if l = want("the answer was lost", 1, 0); l.Op != "auto_merge" || l.Failures != 1 {
		t.Errorf("landing after a lost answer = %+v", l)
	}
	next := now.Add(time.Minute)
	if err := s.SettleLanding(t.Context(), l, "auto_merge", "refused", "no", &next); err != nil {
		t.Fatal(err)
	}
	want("refused", 0, 0)
	now = next
	l = want("time for another try", 1, 0)
	if err := s.SettleLanding(t.Context(), l, "auto_merge", "ok", "", nil); err != nil {
		t.Fatal(err)
	}
	want("landed as far as Worklode can", 0, 0)

	// A rejection takes it back, and an approval lands it again.
	if _, err := castRound(t, s, id, verdict("changes_requested", h), person("a")); err != nil {
		t.Fatal(err)
	}
	u := want("rejected", 0, 1)
	if err := request(l, "merge"); !errors.Is(err, ErrNotApproved) {
		t.Errorf("a landing after the rejection: err = %v, want ErrNotApproved", err)
	}
	if err := s.SettleLanding(t.Context(), u, u.Op, "cancelled", "", nil); err != nil {
		t.Fatal(err)
	}
	want("taken back", 0, 0)
	if ok, err := s.StillApproved(t.Context(), []model.ReviewHead{h}); ok || err != nil {
		t.Errorf("still approved after the rejection: %v, %v", ok, err)
	}
	if _, err := castRound(t, s, id, verdict("approved", h), person("a")); err != nil {
		t.Fatal(err)
	}
	dueStatuses(t, s)
	l = want("approved again", 1, 0)
	if ok, err := s.StillApproved(t.Context(), []model.ReviewHead{h}); !ok || err != nil {
		t.Errorf("still approved = %v, %v", ok, err)
	}

	// Everything a landing names must still hold at the last look.
	for name, move := range map[string]func(*PullRequest){
		"a push":             func(pr *PullRequest) { pr.HeadSHA = headB },
		"another base":       func(pr *PullRequest) { pr.BaseRef = "release" },
		"a draft":            func(pr *PullRequest) { pr.Draft = true },
		"closed by somebody": func(pr *PullRequest) { pr.State = "closed" },
	} {
		putPR(t, s, task, h, move)
		if err := request(l, "merge"); !errors.Is(err, ErrNotApproved) {
			t.Errorf("%s: err = %v, want ErrNotApproved", name, err)
		}
		want(name, 0, 0)
		putPR(t, s, task, h)
	}
	setGate(t, s, "advisory")
	want("advisory", 0, 0)
	if err := request(l, "merge"); !errors.Is(err, ErrNotApproved) {
		t.Errorf("advisory: err = %v, want ErrNotApproved", err)
	}
	setGate(t, s, "enforce")
	want("enforced again", 1, 0)
	if _, err := s.db.Exec(`UPDATE tasks SET state = 'abandoned' WHERE id = $1`, task); err != nil {
		t.Fatal(err)
	}
	want("the task was abandoned", 0, 0)
}

// TestPullLanding: an approved pull request says why it has not merged, in the list
// and in the review, and only while that is about the commit it is at. A new commit
// starts with no failures.
func TestPullLanding(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	now := taskTestNow
	s.SetNowFunc(func() time.Time { return now })
	id, task, h := gateReview(t, s)
	says := func(when, want string) {
		t.Helper()
		r, err := s.GetReview(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		list := openReviews(t, s)
		if len(r.Pulls) != 1 || len(list) != 1 || len(list[0].Pulls) != 1 {
			t.Fatalf("%s: review %+v, list %+v", when, r, list)
		}
		if r.Pulls[0].Landing != want || list[0].Pulls[0].Landing != want {
			t.Errorf("%s: review says %q and the list %q, want %q", when, r.Pulls[0].Landing, list[0].Pulls[0].Landing, want)
		}
	}
	approve := func() GateLanding {
		t.Helper()
		if _, err := castRound(t, s, id, verdict("approved", h), theBot()); err != nil {
			t.Fatal(err)
		}
		dueStatuses(t, s)
		if err := s.RecordMergeStatus(t.Context(), MergeStatus{Repo: h.Repo, SHA: h.HeadSHA}); err != nil {
			t.Fatal(err)
		}
		land, _, err := s.DueGateLandings(t.Context())
		if err != nil || len(land) != 1 || land[0].HeadSHA != h.HeadSHA {
			t.Fatalf("landings = %+v, %v, want one at %s", land, err, h.HeadSHA)
		}
		return land[0]
	}
	l := approve()
	says("not tried yet", "")
	settle := func(op, outcome, message string) {
		t.Helper()
		next := now.Add(time.Hour)
		if err := s.SettleLanding(t.Context(), l, op, outcome, message, &next); err != nil {
			t.Fatal(err)
		}
		l.Failures++
	}
	for _, tc := range []struct{ op, outcome, message, want string }{
		{"merge", "refused", "It has merge conflicts", "It has merge conflicts"},
		{"merge", "refused", "Repository rule violations found\n\nci is expected.", "Repository rule violations found ci is expected."},
		{"merge", "refused", "", "GitHub refused to merge it"},
		{"merge", "error", "Get \"https://api\": EOF", "Worklode could not ask GitHub to merge it, and tries again"},
		{"merge", "requested", "", "Worklode asked GitHub to merge it"},
		{"merge", "ok", "", ""},
		{"auto_merge", "ok", "", "GitHub merges it when its checks pass"},
		{"auto_merge", "cancelled", "", ""},
		{"enqueue", "ok", "", "Worklode put it in the merge queue"},
	} {
		settle(tc.op, tc.outcome, tc.message)
		says(tc.op+" "+tc.outcome, tc.want)
	}
	queue := func(at *time.Time) {
		t.Helper()
		if err := s.Tx(t.Context(), func(tx *sql.Tx) error { return SetPRQueued(tx, h.Repo, h.Number, at) }); err != nil {
			t.Fatal(err)
		}
	}
	drop := func(sha, reason string) {
		t.Helper()
		if err := s.Tx(t.Context(), func(tx *sql.Tx) error { return DropLanding(tx, h.Repo, h.Number, sha, reason) }); err != nil {
			t.Fatal(err)
		}
	}
	queue(&now)
	says("queued", "It is in the merge queue")
	queue(nil)
	for reason, want := range map[string]string{
		"MANUAL":         "It was taken out of the merge queue on GitHub. Add it again there",
		"CI_FAILURE":     "It left the merge queue because its checks failed there",
		"CI_TIMEOUT":     "It left the merge queue because its checks took too long there",
		"MERGE_CONFLICT": "It left the merge queue because of merge conflicts",
		"ROLL_BACK":      "It left the merge queue without merging",
	} {
		drop(h.HeadSHA, reason)
		says("dropped: "+reason, want)
	}
	queue(&now)
	says("queued again by hand", "It is in the merge queue")
	queue(nil)
	drop(h.HeadSHA, "")
	says("added again by hand", "Worklode put it in the merge queue")

	// Turned off by hand. GitHub can say so before it answers Worklode's request,
	// but not once Worklode takes the landing back or tries again.
	const off = "Auto-merge was turned off on GitHub. Turn it on again or merge it there"
	settle("auto_merge", "requested", "")
	drop(headB, LandingDisarmed)
	says("another commit is disarmed", "Worklode asked GitHub to merge it")
	drop(h.HeadSHA, LandingDisarmed)
	settle("auto_merge", "ok", "")
	says("disarmed", off)
	if land, undo, err := s.DueGateLandings(t.Context()); err != nil || len(land)+len(undo) != 0 {
		t.Errorf("disarmed: to land %+v, to take back %+v, %v, want neither", land, undo, err)
	}
	settle("auto_merge", "cancelled", "")
	drop(h.HeadSHA, LandingDisarmed)
	settle("auto_merge", "requested", "")
	settle("auto_merge", "ok", "")
	says("armed again", "GitHub merges it when its checks pass")

	settle("merge", "refused", "It has merge conflicts")
	setGate(t, s, "advisory")
	says("advisory", "")
	setGate(t, s, "enforce")
	for when, move := range map[string]func(*PullRequest){
		"a draft":             func(pr *PullRequest) { pr.Draft = true },
		"another base branch": func(pr *PullRequest) { pr.BaseRef = "release" },
	} {
		putPR(t, s, task, h, move)
		says(when, "")
		putPR(t, s, task, h)
		says("not "+when, "It has merge conflicts")
	}
	if _, err := castRound(t, s, id, verdict("changes_requested", h), theBot()); err != nil {
		t.Fatal(err)
	}
	says("rejected", "")
	if _, err := castRound(t, s, id, verdict("approved", h), theBot()); err != nil {
		t.Fatal(err)
	}
	dueStatuses(t, s)
	if land, _, err := s.DueGateLandings(t.Context()); err != nil || len(land) != 0 {
		t.Errorf("the old commit is tried again before its time: %+v, %v", land, err)
	}

	// The push that solves the conflicts is landed as soon as it is approved.
	h.HeadSHA = headB
	putPR(t, s, task, h)
	says("pushed", "")
	if l = approve(); l.Failures != 0 || l.Op != "merge" {
		t.Errorf("landing of the new commit = %+v, want no failures", l)
	}
	says("the new commit is approved", "")
}
