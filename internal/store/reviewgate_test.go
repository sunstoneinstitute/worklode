package store

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

const (
	gateRepo  = "o/a"
	gateRepo2 = "o/b"
	headA     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	headB     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	headC     = "cccccccccccccccccccccccccccccccccccccccc"
)

// reviewGateFixture is a project with two repositories and the review gate in mode, an
// agent x that writes, an agent bot that reviews, an agent stray that nobody
// chose, and the people a and b.
func reviewGateFixture(t *testing.T, mode string) *Store {
	t.Helper()
	t.Parallel()
	s := reviewFixture(t)
	for _, id := range []string{"x", "bot", "stray"} {
		if err := s.CreateActor(t.Context(), id, "agent", id, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.EnsureServiceActor(t.Context(), GateActorID, "Worklode"); err != nil {
		t.Fatal(err)
	}
	seedParticipant(t, s, "horndb", "x", "member", false)
	for _, repo := range []string{gateRepo, gateRepo2} {
		if err := s.AddRepo(t.Context(), "horndb", repo); err != nil {
			t.Fatal(err)
		}
	}
	setGate(t, s, mode)
	return s
}

func setGate(t *testing.T, s *Store, mode string) {
	t.Helper()
	if err := s.SetProjectSettings(t.Context(), "horndb", rawSettings(t, map[string]any{"review_gate": mode, "review_agent": "bot"})); err != nil {
		t.Fatal(err)
	}
}

// gateTask is a task claimed by x, with a on its roster.
func gateTask(t *testing.T, s *Store) string {
	t.Helper()
	in := defaultTaskInput()
	in.CreatedBy = "a"
	tk := createTask(t, s, taskTestNow, in)
	if _, err := s.Claim(t.Context(), tk.ID, "x", "host:/wt-"+tk.ID, 0); err != nil {
		t.Fatal(err)
	}
	return tk.ID
}

// putPR stores a pull request the way a delivery does. A later call is a later
// delivery.
func putPR(t *testing.T, s *Store, task string, h model.ReviewHead, change ...func(*PullRequest)) {
	t.Helper()
	ref := "side"
	if task != "" {
		ref = task + "-work"
	}
	pr := PullRequest{Repo: h.Repo, Number: h.Number, Title: "t", State: "open", HeadRef: ref, HeadSHA: h.HeadSHA,
		BaseRef: h.BaseRef, URL: "https://github.com/" + h.Repo + "/pull/1", OpenedAt: changesTestNow, UpdatedAt: changesTestNow, Author: "someone"}
	for _, f := range change {
		f(&pr)
	}
	if _, err := upsertPR(t, s, pr, ""); err != nil {
		t.Fatal(err)
	}
}

func prHead(repo string, n int64, sha string) model.ReviewHead {
	return model.ReviewHead{Repo: repo, Number: n, HeadSHA: sha, BaseRef: "main"}
}

func verdict(v string, heads ...model.ReviewHead) model.ReviewRoundInput {
	return model.ReviewRoundInput{Verdict: v, Client: "agent", Heads: heads}
}

// theBot is the configured reviewer whose files the server checked, and person a
// human in their own session.
func theBot(needs ...string) Reviewer { return Reviewer{Actor: "bot", Judged: true, NeedsPerson: needs} }
func person(id string) Reviewer       { return Reviewer{Actor: id, Person: true} }

func gateState(t *testing.T, s *Store, id int64) string {
	t.Helper()
	r, err := s.GetReview(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if r.Gate == nil {
		t.Fatalf("review %d has no gate", id)
	}
	return r.Gate.State
}

// gateReview is an open review of a task's pull request at headA.
func gateReview(t *testing.T, s *Store) (id int64, task string, h model.ReviewHead) {
	t.Helper()
	task = gateTask(t, s)
	h = prHead(gateRepo, 1, headA)
	putPR(t, s, task, h)
	r, err := openChangeReview(t, s, model.OpenReviewInput{Task: task, BaseRef: headA}, "x")
	if err != nil {
		t.Fatal(err)
	}
	return r.ID, task, h
}

// TestGateRead: a review shows its open pull requests, the verdicts' heads and
// what they add up to, and forgets each as the change moves (WL-REQ-1777).
func TestGateRead(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	id, task, h := gateReview(t, s)
	r, err := s.GetReview(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Pulls) != 1 || r.Pulls[0].ReviewHead != h || r.Pulls[0].Author != "someone" || r.Gate.State != "missing" || r.Gate.Mode != "enforce" {
		t.Fatalf("pulls = %+v, gate = %+v", r.Pulls, r.Gate)
	}
	r, err = castRound(t, s, id, verdict("approved", h), theBot())
	if err != nil {
		t.Fatal(err)
	}
	if r.Gate.State != "approved" || r.State != "approved" || !slices.Equal(r.Rounds[0].Heads, []model.ReviewHead{h}) {
		t.Fatalf("after the approval: gate = %+v, state = %s, rounds = %+v", r.Gate, r.State, r.Rounds)
	}
	list, err := s.ListReviews(t.Context(), model.ReviewListParams{})
	if err != nil || len(list) != 1 || list[0].Gate == nil || list[0].Gate.State != "approved" || len(list[0].Pulls) != 1 {
		t.Fatalf("list = %+v, %v", list, err)
	}

	// A new base branch, a push, and a second repository each end it.
	h2 := h
	h2.BaseRef = "release"
	putPR(t, s, task, h2)
	if got := gateState(t, s, id); got != "outdated" {
		t.Errorf("after a new base branch: %s", got)
	}
	putPR(t, s, task, h)
	if got := gateState(t, s, id); got != "approved" {
		t.Errorf("back on the base branch: %s", got)
	}
	putPR(t, s, task, prHead(gateRepo, 1, headB))
	if got := gateState(t, s, id); got != "outdated" {
		t.Errorf("after a push: %s", got)
	}
	putPR(t, s, task, h)
	other := prHead(gateRepo2, 5, headC)
	putPR(t, s, task, other)
	if got := gateState(t, s, id); got != "outdated" {
		t.Errorf("after another repository joined: %s", got)
	}
	if _, err := castRound(t, s, id, verdict("approved", h, other), theBot()); err != nil {
		t.Fatal(err)
	}
	putPR(t, s, task, h, func(pr *PullRequest) { pr.State = "merged" })
	if got := gateState(t, s, id); got != "approved" {
		t.Errorf("after the first of two merged: %s", got)
	}
}

// TestRoundHeads: a verdict on other heads than the change has is refused, and
// nothing of the round is kept.
func TestRoundHeads(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	id, task, h := gateReview(t, s)
	other := prHead(gateRepo2, 5, headC)
	putPR(t, s, task, other)
	thread := []model.OpenThreadInput{{Anchor: changeAnchor("p.go", 1), Intent: "change_request", Body: "no"}}
	wrongBase, wrongSHA := h, h
	wrongBase.BaseRef, wrongSHA.HeadSHA = "dev", headB
	for name, heads := range map[string][]model.ReviewHead{
		"none":         nil,
		"one missing":  {h},
		"one extra":    {h, other, prHead(gateRepo, 9, headB)},
		"other commit": {wrongSHA, other},
		"other base":   {wrongBase, other},
		"one twice":    {h, h},
	} {
		in := verdict("changes_requested", heads...)
		in.Threads = thread
		if _, err := castRound(t, s, id, in, theBot()); !errors.Is(err, ErrHeadsMoved) {
			t.Errorf("%s: err = %v, want ErrHeadsMoved", name, err)
		}
	}
	r, err := s.GetReview(t.Context(), id)
	if err != nil || len(r.Rounds) != 0 || len(r.Threads) != 0 || r.Round != 0 {
		t.Errorf("a refused round left %d rounds and %d threads, %v", len(r.Rounds), len(r.Threads), err)
	}
	if _, err := castRound(t, s, id, verdict("approved", other, h), theBot()); err != nil {
		t.Errorf("the right heads in another order: %v", err)
	}

	// An unknown base branch is not a base branch.
	noBase := prHead(gateRepo, 2, headB)
	noBase.BaseRef = ""
	task2 := gateTask(t, s)
	putPR(t, s, task2, noBase)
	r2, err := openChangeReview(t, s, model.OpenReviewInput{Task: task2, BaseRef: headB}, "x")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := castRound(t, s, r2.ID, verdict("approved", noBase), theBot()); !errors.Is(err, ErrHeadsMoved) {
		t.Errorf("unknown base branch: err = %v, want ErrHeadsMoved", err)
	}
}

// TestRoundWithoutGate: with the gate off, a round needs no heads and the roster
// decides, as before. Heads that are sent are still checked.
func TestRoundWithoutGate(t *testing.T) {
	s := reviewGateFixture(t, "off")
	id, task, h := gateReview(t, s)
	if _, err := castRound(t, s, id, verdict("approved", h), theBot()); !errors.Is(err, ErrForbidden) {
		t.Errorf("not on the roster: err = %v, want ErrForbidden", err)
	}
	if _, err := castRound(t, s, id, verdict("approved", prHead(gateRepo, 1, headB)), person("a")); !errors.Is(err, ErrHeadsMoved) {
		t.Errorf("wrong heads: err = %v, want ErrHeadsMoved", err)
	}
	r, err := castRound(t, s, id, verdict("approved"), person("a"))
	if err != nil || r.State != "approved" {
		t.Fatalf("round without heads = %+v, %v", r, err)
	}
	if r.Gate.Mode != "off" || r.Gate.State != "outdated" {
		t.Errorf("gate = %+v: a verdict without heads never counts", r.Gate)
	}
	if _, err := castRound(t, s, id, verdict("changes_requested"), person("a")); err != nil {
		t.Fatal(err)
	}
	if st := changeTaskState(t, s, task); st != "in_progress" {
		t.Errorf("task state = %s, want in_progress", st)
	}
}

// TestWhoDecides: WL-RULE-1321 where there is a gate.
func TestWhoDecides(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	ctx := t.Context()
	id, task, h := gateReview(t, s)
	mine := func(login string) {
		t.Helper()
		putPR(t, s, task, h, func(pr *PullRequest) { pr.Author = login })
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(name string, by Reviewer) {
		t.Helper()
		for _, v := range []string{"approved", "changes_requested"} {
			if _, err := castRound(t, s, id, verdict(v, h), by); !errors.Is(err, ErrForbidden) {
				t.Errorf("%s: %s: err = %v, want ErrForbidden", name, v, err)
			}
		}
	}
	refused("the lease holder", Reviewer{Actor: "x"})
	refused("a person behind an agent's client", Reviewer{Actor: "a"})
	refused("a task token", Reviewer{Actor: "bot", TaskToken: true, Judged: true})
	exec(`UPDATE tasks SET assignee = 'bot' WHERE id = $1`, task)
	refused("the assignee", theBot())
	exec(`UPDATE tasks SET assignee = NULL WHERE id = $1`, task)
	exec(`UPDATE actors SET github_username = 'Bot-Account' WHERE id = 'bot'`)
	mine("bot-account")
	refused("the author of the pull request", theBot())
	mine("someone")

	// The lease moved from bot to x: bot wrote part of it.
	exec(`INSERT INTO leases (task_id, actor_id, worktree, acquired_at, expires_at, released_at)
	      SELECT task_id, 'bot', worktree, acquired_at, expires_at, acquired_at FROM leases WHERE task_id = $1`, task)
	refused("a past lease holder", theBot())
	exec(`DELETE FROM leases WHERE actor_id = 'bot'`)

	// An agent nobody chose is heard, and changes nothing.
	r, err := castRound(t, s, id, verdict("approved", h), Reviewer{Actor: "stray"})
	if err != nil || r.Gate.State != "missing" || len(r.Rounds) != 1 {
		t.Errorf("a stray agent's approval: %+v, %v", r.Gate, err)
	}
	if r, err = castRound(t, s, id, verdict("changes_requested", h), Reviewer{Actor: "stray"}); err != nil || r.Gate.State != "missing" {
		t.Errorf("a stray agent's rejection: %+v, %v", r.Gate, err)
	}
	if st := changeTaskState(t, s, task); st != "in_review" {
		t.Errorf("a stray agent moved the task to %s", st)
	}
	// Nor does an approval nobody checked the files of.
	if r, err = castRound(t, s, id, verdict("approved", h), Reviewer{Actor: "bot"}); err != nil || r.Gate.State == "approved" {
		t.Errorf("an approval nobody checked: %+v, %v", r.Gate, err)
	}

	// A person decides what their own agent wrote: assigned to them, opened with
	// their account, but not while they hold the lease.
	exec(`UPDATE tasks SET assignee = 'b' WHERE id = $1`, task)
	if r, err = castRound(t, s, id, verdict("approved", h), person("b")); err != nil || r.Gate.State != "approved" {
		t.Fatalf("a person on their own agent's change: %v", err)
	}
	if last := r.Rounds[len(r.Rounds)-1]; !last.SelfReview {
		t.Error("the round is not marked a self review")
	}
	if r, err = castRound(t, s, id, verdict("approved", h), person("a")); err != nil || r.Rounds[len(r.Rounds)-1].SelfReview {
		t.Errorf("another person's round is marked a self review, or %v", err)
	}
	exec(`UPDATE leases SET actor_id = 'b' WHERE task_id = $1`, task)
	refused("a person who holds the lease", person("b"))
}

// TestRoundNeedsPerson: the server's reasons are kept whatever the agent says, the
// agent's are added, and a person settles both.
func TestRoundNeedsPerson(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	id, _, h := gateReview(t, s)
	in := verdict("approved", h)
	in.NeedsPerson = []string{"  removes a\ncommand ", "", "a database migration"}
	r, err := castRound(t, s, id, in, theBot("a database migration"))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a database migration", "removes a command"}; r.Gate.State != "needs_person" || !slices.Equal(r.Gate.NeedsPerson, want) ||
		!slices.Equal(r.Rounds[0].NeedsPerson, want) || r.State != "open" {
		t.Errorf("gate = %+v, rounds = %+v, state = %s", r.Gate, r.Rounds, r.State)
	}
	if r, err = castRound(t, s, id, verdict("approved", h), person("a")); err != nil || r.Gate.State != "approved" {
		t.Errorf("after a person approved: %+v, %v", r.Gate, err)
	}
	in.NeedsPerson = []string{strings.Repeat("x", maxNeedsPersonLength+1)}
	if _, err := castRound(t, s, id, in, theBot()); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("a reason that is too long: err = %v", err)
	}
	in.NeedsPerson = slices.Repeat([]string{"y"}, maxNeedsPerson+1)
	if _, err := castRound(t, s, id, in, theBot()); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("too many reasons: err = %v", err)
	}
}

// TestRoundResolves: an approval clears the requests it answers. An agent clears
// its own only, and a person any.
func TestRoundResolves(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	id, task, h := gateReview(t, s)
	in := verdict("changes_requested", h)
	in.Threads = []model.OpenThreadInput{{Anchor: changeAnchor("p.go", 1), Intent: "change_request", Body: "no"}}
	r, err := castRound(t, s, id, in, theBot())
	if err != nil || r.Gate.State != "rejected" || r.State != "changes_requested" {
		t.Fatalf("gate = %+v, %v", r.Gate, err)
	}
	if st := changeTaskState(t, s, task); st != "in_progress" {
		t.Errorf("task state after a rejection = %s, want in_progress", st)
	}
	bots := r.Threads[0].ID
	if _, err := castRound(t, s, id, verdict("approved", h), theBot()); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("approval over an open request: err = %v, want ErrInvalidInput", err)
	}
	as, err := openThread(t, s, id, in.Threads[0], "a")
	if err != nil {
		t.Fatal(err)
	}
	ok := verdict("approved", h)
	ok.Resolve = []int64{bots, as.ID}
	if _, err := castRound(t, s, id, ok, theBot()); !errors.Is(err, ErrForbidden) {
		t.Errorf("an agent resolves a person's thread: err = %v, want ErrForbidden", err)
	}
	ok.Resolve = []int64{bots, 999999}
	if _, err := castRound(t, s, id, ok, person("a")); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("a thread that is not there: err = %v, want ErrInvalidInput", err)
	}
	if got := gateState(t, s, id); got != "rejected" {
		t.Errorf("a refused round resolved threads: %s", got)
	}
	ok.Resolve = []int64{bots, as.ID, bots}
	if r, err = castRound(t, s, id, ok, person("a")); err != nil || r.Gate.State != "approved" {
		t.Fatalf("a person overrules the agent: %+v, %v", r, err)
	}
	// Settling what is settled is no error: another reviewer got there first.
	if _, err = castRound(t, s, id, ok, person("a")); err != nil {
		t.Errorf("resolve again: %v", err)
	}
}

// TestAdvisoryMovesNoTask: an advisory gate records a rejection and leaves the
// task where it was.
func TestAdvisoryMovesNoTask(t *testing.T) {
	s := reviewGateFixture(t, "advisory")
	id, task, h := gateReview(t, s)
	for _, by := range []Reviewer{theBot(), person("a")} {
		r, err := castRound(t, s, id, verdict("changes_requested", h), by)
		if err != nil || r.Gate.State != "rejected" {
			t.Fatalf("gate = %+v, %v", r.Gate, err)
		}
		if st := changeTaskState(t, s, task); st != "in_review" {
			t.Errorf("%s moved the task to %s", by.Actor, st)
		}
	}
}

// TestWaitingReviews: the agent sees what it has no verdict on yet, and a person
// what only a person can decide.
func TestWaitingReviews(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	id, task, h := gateReview(t, s)
	waiting := func(actor string, isPerson bool) bool {
		t.Helper()
		list, err := s.WaitingReviews(t.Context(), model.ReviewListParams{Open: true}, actor, isPerson)
		if err != nil {
			t.Fatal(err)
		}
		return len(list) == 1 && list[0].ID == id && len(list[0].Pulls) > 0
	}
	check := func(when string, bot, a bool) {
		t.Helper()
		if got := waiting("bot", false); got != bot {
			t.Errorf("%s: waits for the agent = %v, want %v", when, got, bot)
		}
		if got := waiting("a", true); got != a {
			t.Errorf("%s: waits for a person = %v, want %v", when, got, a)
		}
		if waiting("stray", false) || waiting("x", false) {
			t.Errorf("%s: waits for an agent nobody chose", when)
		}
	}
	check("new", true, false)
	putPR(t, s, task, h, func(pr *PullRequest) { pr.Draft = true })
	check("a draft", false, false)
	putPR(t, s, task, h)
	if _, err := castRound(t, s, id, verdict("approved", h), theBot("a database migration")); err != nil {
		t.Fatal(err)
	}
	check("approved, needs a person", false, true)
	if _, err := castRound(t, s, id, verdict("approved", h), person("a")); err != nil {
		t.Fatal(err)
	}
	check("approved", false, false)
	h2 := prHead(gateRepo, 1, headB)
	putPR(t, s, task, h2)
	check("after a push", true, false)
	if _, err := castRound(t, s, id, verdict("changes_requested", h2), theBot()); err != nil {
		t.Fatal(err)
	}
	check("rejected", false, false)
	h3 := prHead(gateRepo, 1, headC)
	putPR(t, s, task, h3)
	if _, err := castRound(t, s, id, verdict("approved", h3), person("a")); err != nil {
		t.Fatal(err)
	}
	check("a person approved first", false, false)

	// With no agent that may decide, a person has to.
	putPR(t, s, task, prHead(gateRepo, 1, strings.Repeat("d", 40)))
	if _, err := s.db.Exec(`UPDATE tasks SET assignee = 'bot' WHERE id = $1`, task); err != nil {
		t.Fatal(err)
	}
	check("the agent is the assignee", false, true)
	setGate(t, s, "off")
	check("gate off", false, false)
}

// TestThreadResolver: under an enforced gate the author of a change does not
// settle what stands against it.
func TestThreadResolver(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	id, _, _ := gateReview(t, s)
	th, err := openThread(t, s, id, model.OpenThreadInput{Anchor: changeAnchor("p.go", 1), Intent: "change_request", Body: "no"}, "bot")
	if err != nil {
		t.Fatal(err)
	}
	may := func(by Reviewer) error {
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		return CheckThreadResolver(tx, th.ID, by)
	}
	if err := may(Reviewer{Actor: "x"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("the author: err = %v, want ErrForbidden", err)
	}
	if err := may(Reviewer{Actor: "stray"}); !errors.Is(err, ErrForbidden) {
		t.Errorf("another agent: err = %v, want ErrForbidden", err)
	}
	for _, by := range []Reviewer{{Actor: "bot"}, person("a")} {
		if err := may(by); err != nil {
			t.Errorf("%s: %v", by.Actor, err)
		}
	}
	// Nor does an author's round that says the line is gone.
	r, err := submitChangeRound(t, s, id, model.ReviewRoundInput{BaseRef: headB,
		Reanchors: []model.ThreadReanchor{{Thread: th.ID, Status: "obsolete"}}}, "x")
	if err != nil || r.Threads[0].Status != "open" || r.Gate.State != "rejected" {
		t.Errorf("after the author's round: %+v, %v", r, err)
	}
	setGate(t, s, "advisory")
	if err := may(Reviewer{Actor: "x"}); err != nil {
		t.Errorf("the author under an advisory gate: %v", err)
	}
}

func TestReviewGateSettings(t *testing.T) {
	s := reviewGateFixture(t, "enforce")
	for name, kv := range map[string]map[string]any{
		"mode":            {"review_gate": "strict"},
		"mode is a flag":  {"review_gate": true},
		"no such actor":   {"review_agent": "nobody"},
		"a person":        {"review_agent": "a"},
		"no name":         {"review_agent": ""},
		"a service actor": {"review_agent": GateActorID},
	} {
		if err := s.SetProjectSettings(t.Context(), "horndb", rawSettings(t, kv)); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", name, err)
		}
	}
	if err := s.SetProjectSettings(t.Context(), "horndb", rawSettings(t, map[string]any{"review_agent": nil, "review_gate": nil})); err != nil {
		t.Errorf("clear: %v", err)
	}
}
