package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// reviewFixture is openTaskStore plus reviewers a and b and the actor that
// opens reviews.
func reviewFixture(t *testing.T) *Store {
	t.Helper()
	s := openTaskStore(t)
	for _, id := range []string{"a", "b", "opener"} {
		if err := s.CreateActor(t.Context(), id, "human", id, false); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// openReview runs OpenReview in its own event, the way the API will.
func openReview(t *testing.T, s *Store, docID int64) (*model.Review, error) {
	t.Helper()
	var r *model.Review
	_, _, err := s.RecordEvent(t.Context(), "cli", nextExt(t), "review.open", nil,
		func(tx *sql.Tx, eventID int64) error {
			var err error
			r, err = OpenReview(tx, taskTestNow, model.OpenReviewInput{Doc: docID}, "opener", eventID)
			return err
		})
	return r, err
}

// TestOpenDocReview: opening a review over a draft spec reads the roster
// from doc_reviewers, opens an approvals lane per reviewer (WL-REQ-1324), and
// gives each reviewer one review task, adopting the unassigned one the
// doc-lifecycle subscriber minted before minting more (WL-REQ-1778).
func TestOpenDocReview(t *testing.T) {
	s := reviewFixture(t)
	doc := docForApproval(t, s, "reviewed", 1)
	assignDocReviewers(t, s, doc.ID, []string{"a", "b"})
	lifecycle := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "horndb", Title: "Review the spec", Priority: "medium",
		Kind: "review", CreatedBy: "stig", AboutDoc: doc.ID,
	})

	r, err := openReview(t, s, doc.ID)
	if err != nil {
		t.Fatalf("OpenReview: %v", err)
	}
	if r.State != "open" || r.Subject != "doc" || r.Doc != doc.ID || r.BaseRef != "1" || r.Round != 0 || r.OpenedBy != "opener" {
		t.Errorf("review = %+v, want open doc review at base_ref 1, round 0, opened by opener", r)
	}
	if !slices.Equal(r.Reviewers, []string{"a", "b"}) {
		t.Errorf("Reviewers = %v, want [a b]", r.Reviewers)
	}

	approvals, err := s.ListApprovalsForEntityCtx(t.Context(), "doc", DocEntityID(doc.ID))
	if err != nil {
		t.Fatal(err)
	}
	var lanes []string
	for _, a := range approvals {
		if a.State == "awaiting" && a.SubjectRevision == "1" {
			lanes = append(lanes, a.Lane)
		}
	}
	slices.Sort(lanes)
	if !slices.Equal(lanes, []string{"a", "b"}) {
		t.Errorf("awaiting lanes at revision 1 = %v, want [a b]", lanes)
	}

	tasks, err := s.ListTasks(t.Context(), TaskFilter{AboutDoc: doc.ID, Kind: "review"})
	if err != nil {
		t.Fatal(err)
	}
	assignees := map[string]string{}
	for _, task := range tasks {
		assignees[task.Assignee] = task.ID
	}
	if len(tasks) != 2 || assignees["a"] != lifecycle.ID || assignees["b"] == "" {
		t.Errorf("review tasks = %v, want the lifecycle task adopted by a and one minted for b", assignees)
	}

	if _, err := openReview(t, s, doc.ID); !errors.Is(err, ErrReviewOpen) {
		t.Errorf("second OpenReview err = %v, want ErrReviewOpen", err)
	}

	bare := docForApproval(t, s, "unreviewed", 2)
	if _, err := openReview(t, s, bare.ID); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("OpenReview with no reviewers err = %v, want ErrInvalidInput", err)
	}

	_, _, err = s.RecordEvent(t.Context(), "cli", nextExt(t), "review.open", nil,
		func(tx *sql.Tx, eventID int64) error {
			_, err := OpenReview(tx, taskTestNow, model.OpenReviewInput{Task: lifecycle.ID}, "opener", eventID)
			return err
		})
	if !errors.Is(err, ErrInvalidInput) {
		t.Errorf("OpenReview over a task err = %v, want ErrInvalidInput", err)
	}
}

// TestOpenDocReviewNoSecondTask: a reviewer who already holds an open review
// task about the document gets no second one.
func TestOpenDocReviewNoSecondTask(t *testing.T) {
	s := reviewFixture(t)
	doc := docForApproval(t, s, "held", 1)
	assignDocReviewers(t, s, doc.ID, []string{"a"})
	held := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "horndb", Title: "Review it", Priority: "medium",
		Kind: "review", CreatedBy: "stig", AboutDoc: doc.ID,
	})
	if _, err := s.db.Exec(`UPDATE tasks SET assignee = 'a' WHERE id = $1`, held.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := openReview(t, s, doc.ID); err != nil {
		t.Fatal(err)
	}
	tasks, err := s.ListTasks(t.Context(), TaskFilter{AboutDoc: doc.ID, Kind: "review"})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 {
		t.Errorf("review tasks = %d, want 1", len(tasks))
	}
}

// TestGetReview: the read carries the roster, each thread with its messages,
// and the rounds; reviewAuthor of a document review is the document's owner.
func TestGetReview(t *testing.T) {
	s := reviewFixture(t)
	doc := docForApproval(t, s, "read", 1)
	assignDocReviewers(t, s, doc.ID, []string{"a", "b"})
	r, err := openReview(t, s, doc.ID)
	if err != nil {
		t.Fatal(err)
	}
	var thread int64
	if err := s.db.QueryRow(
		`INSERT INTO review_threads (review_id, doc_id, version, byte_start, byte_end, quote, doc_anchor, intent, author_id, created_at)
		 VALUES ($1, $2, 1, 0, 3, '---', 'sec-1', 'question', 'a', $3) RETURNING id`,
		r.ID, doc.ID, taskTestNow).Scan(&thread); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(
		`INSERT INTO review_messages (thread_id, review_id, seq, actor_id, role, body, created_at)
		 VALUES ($1, $2, 1, 'a', 'reviewer', 'why?', $3), ($1, $2, 2, 'stig', 'author', 'because', $3)`,
		thread, r.ID, taskTestNow); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(
		`INSERT INTO review_rounds (review_id, round, actor_id, client, base_ref, verdict, submitted_at)
		 VALUES ($1, 1, 'a', 'cli', '1', 'approved', $2)`, r.ID, taskTestNow); err != nil {
		t.Fatal(err)
	}

	got, err := s.GetReview(t.Context(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Reviewers, []string{"a", "b"}) {
		t.Errorf("Reviewers = %v", got.Reviewers)
	}
	if len(got.Threads) != 1 {
		t.Fatalf("Threads = %+v, want 1", got.Threads)
	}
	th := got.Threads[0]
	if th.Intent != "question" || th.Status != "open" || th.Author != "a" || th.Anchor.Doc != doc.ID ||
		th.Anchor.Quote != "---" || th.Anchor.ByteEnd != 3 || th.Anchor.DocAnchor != "sec-1" {
		t.Errorf("thread = %+v", th)
	}
	if len(th.Messages) != 2 || th.Messages[0].Body != "why?" || th.Messages[1].Role != "author" || th.Messages[1].Seq != 2 {
		t.Errorf("messages = %+v", th.Messages)
	}
	if len(got.Rounds) != 1 || got.Rounds[0].Verdict != "approved" || got.Rounds[0].Actor != "a" || got.Rounds[0].Client != "cli" {
		t.Errorf("rounds = %+v", got.Rounds)
	}

	if _, err := s.GetReview(t.Context(), r.ID+1000); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetReview(missing) err = %v, want ErrNotFound", err)
	}

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	author, err := reviewAuthor(tx, got)
	if err != nil || author != "stig" {
		t.Errorf("reviewAuthor = %q, %v, want stig", author, err)
	}
}

// TestListReviews: subject, reviewer (in the roster), state and open filter.
func TestListReviews(t *testing.T) {
	s := reviewFixture(t)
	d1 := docForApproval(t, s, "one", 1)
	d2 := docForApproval(t, s, "two", 2)
	assignDocReviewers(t, s, d1.ID, []string{"a"})
	assignDocReviewers(t, s, d2.ID, []string{"b"})
	r1, err := openReview(t, s, d1.ID)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := openReview(t, s, d2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE reviews SET state = 'closed', closed_at = $2 WHERE id = $1`, r2.ID, taskTestNow); err != nil {
		t.Fatal(err)
	}

	ids := func(p model.ReviewListParams) []int64 {
		t.Helper()
		got, err := s.ListReviews(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		var out []int64
		for _, r := range got {
			out = append(out, r.ID)
		}
		return out
	}
	for name, tc := range map[string]struct {
		p    model.ReviewListParams
		want []int64
	}{
		"all":      {model.ReviewListParams{}, []int64{r1.ID, r2.ID}},
		"subject":  {model.ReviewListParams{Subject: "doc"}, []int64{r1.ID, r2.ID}},
		"change":   {model.ReviewListParams{Subject: "change"}, nil},
		"reviewer": {model.ReviewListParams{Reviewer: "b"}, []int64{r2.ID}},
		"state":    {model.ReviewListParams{State: "open"}, []int64{r1.ID}},
		"open":     {model.ReviewListParams{Open: true}, []int64{r1.ID}},
		"project":  {model.ReviewListParams{Project: "horndb"}, []int64{r1.ID, r2.ID}},
		"another":  {model.ReviewListParams{Project: "nope"}, nil},
		"both":     {model.ReviewListParams{Project: "horndb", Open: true}, []int64{r1.ID}},
	} {
		if got := ids(tc.p); !slices.Equal(got, tc.want) {
			t.Errorf("%s: ids = %v, want %v", name, got, tc.want)
		}
	}
}

// TestReviewNamesItsSubject: a review of each kind says which project its
// subject is in, what people call it, where it is read, and who is on it.
func TestReviewNamesItsSubject(t *testing.T) {
	s := reviewFixture(t)
	doc := docForApproval(t, s, "named", 7)
	assignDocReviewers(t, s, doc.ID, []string{"a", "b"})
	ofDoc, err := openReview(t, s, doc.ID)
	if err != nil {
		t.Fatal(err)
	}
	task := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "horndb", Title: "the change", Body: "b", Priority: "medium", Kind: "feature", CreatedBy: "stig",
	})
	rule := addRule(t, s, "horndb", "requirement", "the rule", "It holds.")
	var ofTask, ofRule int64
	// OpenReview refuses a rule and a task nobody reviews; the page still lists both.
	for _, q := range []struct {
		id   *int64
		sql  string
		what any
	}{
		{&ofTask, `INSERT INTO reviews (task_id, subject, base_ref, opened_by, opened_at) VALUES ($1, 'change', 'sha', 'stig', $2) RETURNING id`, task.ID},
		{&ofRule, `INSERT INTO reviews (rule_id, subject, base_ref, opened_by, opened_at) VALUES ($1, 'rule', '1', 'stig', $2) RETURNING id`, rule.ID},
	} {
		if err := s.db.QueryRow(q.sql, q.what, taskTestNow).Scan(q.id); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ListReviews(t.Context(), model.ReviewListParams{Project: "horndb"})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[int64]model.Review{}
	for _, r := range got {
		byID[r.ID] = r
	}
	for id, want := range map[int64][3]string{
		ofDoc.ID: {"HDB-SPEC-7", string(doc.Title), "/projects/horndb/spec/7"},
		ofTask:   {task.ID, "the change", "/tasks/" + task.ID},
		ofRule:   {rule.Ref, "the rule", fmt.Sprintf("/projects/horndb/rule/%d", rule.Number)},
	} {
		r := byID[id]
		if r.Project != "horndb" || [3]string{r.SubjectRef, r.SubjectTitle, r.SubjectURL} != want {
			t.Errorf("review of %s: %q %q %q in %q", want[0], r.SubjectRef, r.SubjectTitle, r.SubjectURL, r.Project)
		}
	}
	if r := byID[ofDoc.ID]; !slices.Equal(r.Reviewers, []string{"a", "b"}) || len(r.ReviewerNames) != 2 || r.OpenedByName == "" {
		t.Errorf("people = %v, %v, opened by %q", r.Reviewers, r.ReviewerNames, r.OpenedByName)
	}
	if r := byID[ofTask]; r.Reviewers == nil || len(r.Reviewers) != 0 {
		t.Errorf("reviewers = %#v, want an empty list", r.Reviewers)
	}
	one, err := s.GetReview(t.Context(), ofRule)
	if err != nil {
		t.Fatal(err)
	}
	if one.SubjectRef != rule.Ref || one.SubjectTitle != "the rule" {
		t.Errorf("GetReview names %q %q", one.SubjectRef, one.SubjectTitle)
	}
}

// TestReviewNamesAPullRequest: a review of a pull request with no task is in the
// project of its repository and named after the pull request.
func TestReviewNamesAPullRequest(t *testing.T) {
	s := reviewGateFixture(t, "advisory")
	putPR(t, s, "", prHead(gateRepo, 7, headA))
	var id int64
	if err := s.db.QueryRow(
		`INSERT INTO reviews (pr_repo, pr_number, subject, base_ref, opened_by, opened_at)
		 VALUES ($1, 7, 'change', $2, $3, $4) RETURNING id`, gateRepo, headA, GateActorID, taskTestNow).Scan(&id); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListReviews(t.Context(), model.ReviewListParams{Project: "horndb"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != id {
		t.Fatalf("reviews of the project = %+v, want review %d", got, id)
	}
	r := got[0]
	if r.Project != "horndb" || r.SubjectRef != gateRepo+"#7" || r.SubjectTitle != "t" || r.SubjectURL != "https://github.com/"+gateRepo+"/pull/1" {
		t.Errorf("named %q %q %q in %q", r.SubjectRef, r.SubjectTitle, r.SubjectURL, r.Project)
	}
	if r.Gate == nil || len(r.Pulls) != 1 {
		t.Errorf("gate %v and pulls %v, want both", r.Gate, r.Pulls)
	}
	if got, err := s.ListReviews(t.Context(), model.ReviewListParams{Project: "other"}); err != nil || len(got) != 0 {
		t.Errorf("reviews of another project = %v, %v", got, err)
	}
}

// setTaskReviewers drives SetTaskReviewers through RecordEvent, the way the
// API does.
func setTaskReviewers(t *testing.T, s *Store, taskID string, reviewers []string) error {
	t.Helper()
	_, _, err := s.RecordEvent(t.Context(), "cli", nextExt(t), "task.reviewers_set", nil,
		func(tx *sql.Tx, eventID int64) error {
			return SetTaskReviewers(tx, taskTestNow, taskID, "opener", reviewers, eventID)
		})
	return err
}

func readTaskReviewers(t *testing.T, s *Store, taskID string) []string {
	t.Helper()
	got, err := s.TaskReviewers(t.Context(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// TestTaskReviewers: whole-list replace in assignment order, unknown actors
// and closed tasks refused (WL-REQ-1322).
func TestTaskReviewers(t *testing.T) {
	s := reviewFixture(t)
	task := createTask(t, s, taskTestNow, TaskInput{
		ProjectID: "horndb", Title: "t", Priority: "medium", Kind: "feature", CreatedBy: "stig",
	})
	if err := setTaskReviewers(t, s, task.ID, []string{"b", "a"}); err != nil {
		t.Fatal(err)
	}
	if got := readTaskReviewers(t, s, task.ID); !slices.Equal(got, []string{"b", "a"}) {
		t.Errorf("reviewers = %v, want [b a]", got)
	}
	if err := setTaskReviewers(t, s, task.ID, []string{"b"}); err != nil {
		t.Fatal(err)
	}
	if got := readTaskReviewers(t, s, task.ID); !slices.Equal(got, []string{"b"}) {
		t.Errorf("reviewers = %v, want [b]", got)
	}
	if err := setTaskReviewers(t, s, task.ID, []string{"b", "nobody"}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("unknown actor: want ErrInvalidInput, got %v", err)
	}
	if got := readTaskReviewers(t, s, task.ID); !slices.Equal(got, []string{"b"}) {
		t.Errorf("refused set changed reviewers to %v", got)
	}
	if err := transition(t, s, taskTestNow, task.ID, "ready", "abandoned"); err != nil {
		t.Fatal(err)
	}
	if err := setTaskReviewers(t, s, task.ID, []string{"a"}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("abandoned task: want ErrInvalidInput, got %v", err)
	}
	if err := setTaskReviewers(t, s, "WL-99999", []string{"a"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown task: want ErrNotFound, got %v", err)
	}
}
