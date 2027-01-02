package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/kg/iri"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// ReviewStanding is what decides whether a review can open on a document:
// OpenReview refuses one with no reviewers, or with a review still open.
type ReviewStanding struct {
	Reviewers int
	Open      int64 // the open review's id, 0 when there is none
}

// ReviewStandings returns the standing of each of docs, by document id.
func (s *Store) ReviewStandings(ctx context.Context, docs []int64) (map[int64]ReviewStanding, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT d.id,
       (SELECT count(*) FROM doc_reviewers v WHERE v.doc_id = d.id),
       coalesce((SELECT max(r.id) FROM reviews r WHERE r.doc_id = d.id AND r.state = 'open'), 0)
  FROM docs d
 WHERE d.id = ANY($1)`, docs)
	if err != nil {
		return nil, fmt.Errorf("review standings: %w", err)
	}
	defer rows.Close()
	out := map[int64]ReviewStanding{}
	for rows.Next() {
		var doc int64
		var standing ReviewStanding
		if err := rows.Scan(&doc, &standing.Reviewers, &standing.Open); err != nil {
			return nil, fmt.Errorf("scan review standing: %w", err)
		}
		out[doc] = standing
	}
	return out, rows.Err()
}

// OpenReview opens a review over a document (WL-REQ-1324). The roster is the
// document's doc_reviewers; each reviewer gets an awaiting approvals lane at
// the current version and one review task about the document (WL-REQ-1778).
// A second open review on the same document is ErrReviewOpen.
func OpenReview(tx *sql.Tx, now time.Time, in model.OpenReviewInput, actorID string, eventID int64) (*model.Review, error) {
	if in.Task != "" {
		if in.Doc != 0 {
			return nil, fmt.Errorf("name a document or a task, not both: %w", ErrInvalidInput)
		}
		return openTaskReview(tx, now, in, actorID, eventID)
	}
	if in.Doc == 0 {
		return nil, fmt.Errorf("name a document or a task to review: %w", ErrInvalidInput)
	}
	d, err := lockDoc(tx, in.Doc)
	if err != nil {
		return nil, err
	}
	if d.status == "superseded" {
		return nil, fmt.Errorf("doc %d is superseded and cannot be reviewed: %w", in.Doc, ErrInvalidInput)
	}
	reviewers, err := docReviewers(tx, in.Doc)
	if err != nil {
		return nil, err
	}
	if len(reviewers) == 0 {
		return nil, fmt.Errorf("doc %d has no reviewers; add them with `lode doc reviewers add` first: %w", in.Doc, ErrInvalidInput)
	}
	ts := now.UTC().Truncate(time.Second)
	var id int64
	err = tx.QueryRow(
		`INSERT INTO reviews (doc_id, subject, state, base_ref, round, opened_by, opened_at)
		 VALUES ($1, 'doc', 'open', $2, 0, $3, $4) RETURNING id`,
		in.Doc, strconv.Itoa(d.version), actorID, ts).Scan(&id)
	if isUniqueViolationOn(err, "reviews_open_doc") {
		return nil, fmt.Errorf("doc %d: %w", in.Doc, ErrReviewOpen)
	}
	if err != nil {
		return nil, fmt.Errorf("open review of doc %d: %w", in.Doc, err)
	}
	if err := RequestDocApproval(tx, ts, in.Doc, d.version); err != nil {
		return nil, err
	}
	if err := assignReviewTasks(tx, ts, id, in.Doc, d.project, reviewers, actorID, eventID); err != nil {
		return nil, err
	}
	if err := recordReviewEvent(tx, ts, "wl:ReviewOpened", iri.CURIE(iri.Review(id)), actorID, eventID, nil); err != nil {
		return nil, err
	}
	return getReview(context.Background(), tx, id)
}

var gitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// openTaskReview opens a review over a task's change (WL-REQ-1324, WL-REQ-1778).
// The task must be in_progress, in_review, or ready with in.AllowReady; the
// first and last move it to in_review. The roster is task_reviewers, set to
// the creator (a human) or the project lead first when empty (WL-REQ-1779).
// Each reviewer gets a review task the reviewed task buildDependsOn.
func openTaskReview(tx *sql.Tx, now time.Time, in model.OpenReviewInput, actorID string, eventID int64) (*model.Review, error) {
	if !gitSHA.MatchString(in.BaseRef) {
		return nil, fmt.Errorf("base_ref must be a 40-hex git sha, got %q: %w", in.BaseRef, ErrInvalidInput)
	}
	var state, project, createdBy, creatorKind string
	err := tx.QueryRow(
		`SELECT t.state, t.project_id, coalesce(t.created_by, ''), coalesce(a.kind, '')
		   FROM tasks t LEFT JOIN actors a ON a.id = t.created_by
		  WHERE t.id = $1 AND t.deleted_at IS NULL FOR UPDATE OF t`, in.Task).Scan(&state, &project, &createdBy, &creatorKind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("task %s: %w", in.Task, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read task %s: %w", in.Task, err)
	}
	ts := now.UTC().Truncate(time.Second)
	switch {
	case state == "in_review":
	case state == "in_progress":
	case state == "ready" && in.AllowReady:
	case state == "ready":
		return nil, fmt.Errorf("task %s is ready, not started; open the review with allow_ready to review it anyway: %w", in.Task, ErrInvalidInput)
	case state == "draft":
		return nil, fmt.Errorf("task %s is a draft and has no change to review: %w", in.Task, ErrInvalidInput)
	default:
		return nil, fmt.Errorf("task %s is %s; file a new task for the follow-up change: %w", in.Task, state, ErrInvalidInput)
	}
	reviewers, err := taskReviewers(context.Background(), tx, in.Task)
	if err != nil {
		return nil, err
	}
	if len(reviewers) == 0 {
		def := ""
		if creatorKind == "human" {
			def = createdBy
		} else if err := tx.QueryRow(
			`SELECT coalesce((SELECT actor_id FROM project_participants WHERE project_id = $1 AND is_lead LIMIT 1), '')`,
			project).Scan(&def); err != nil {
			return nil, fmt.Errorf("read lead of project %s: %w", project, err)
		}
		if def == "" {
			return nil, fmt.Errorf("task %s has no reviewers and no creator or project lead to default to; set them with `lode task set reviewers`: %w", in.Task, ErrInvalidInput)
		}
		reviewers = []string{def}
		if err := SetTaskReviewers(tx, ts, in.Task, actorID, reviewers, eventID); err != nil {
			return nil, err
		}
	}
	var id int64
	var baseRef string
	// Worklode opens a review itself where there is a gate. Whoever opens one after
	// that takes it over: the reviewers and the task's move are still to come.
	err = tx.QueryRow(
		`UPDATE reviews SET opened_by = $2, opened_at = $3 WHERE task_id = $1 AND state <> 'closed' AND opened_by = $4 RETURNING id, base_ref`,
		in.Task, actorID, ts, GateActorID).Scan(&id, &baseRef)
	if err == nil && baseRef != in.BaseRef {
		err = advanceReview(tx, id, in.BaseRef)
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRow(
			`INSERT INTO reviews (task_id, subject, state, base_ref, round, opened_by, opened_at)
			 VALUES ($1, 'change', 'open', $2, 0, $3, $4) RETURNING id`,
			in.Task, in.BaseRef, actorID, ts).Scan(&id)
	}
	if isUniqueViolationOn(err, "reviews_open_task") {
		return nil, fmt.Errorf("task %s: %w", in.Task, ErrReviewOpen)
	}
	if err != nil {
		return nil, fmt.Errorf("open review of task %s: %w", in.Task, err)
	}
	if state != "in_review" {
		if err := Transition(tx, ts, in.Task, state, "in_review", eventID); err != nil {
			return nil, err
		}
	}
	prows, err := tx.Query(`SELECT url FROM github_pull_requests WHERE task_id = $1 AND url IS NOT NULL AND url <> '' ORDER BY repo, number`, in.Task)
	if err != nil {
		return nil, fmt.Errorf("PRs for task %s: %w", in.Task, err)
	}
	urls, err := collectRows(prows, "PRs for task "+in.Task, scanString)
	if err != nil {
		return nil, err
	}
	body := fmt.Sprintf("Review %d over the change of %s is open. Read it with `lode review show %d`.\n", id, in.Task, id)
	if len(urls) > 0 {
		body += "\nPull requests:\n"
		for _, u := range urls {
			body += "- " + u + "\n"
		}
	}
	for _, r := range reviewers {
		rt, err := CreateTask(tx, ts, TaskInput{
			ProjectID: project,
			Kind:      "review",
			Priority:  "medium",
			Title:     fmt.Sprintf("Review %s", in.Task),
			Body:      body,
			CreatedBy: actorID,
		}, eventID)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`UPDATE tasks SET assignee = $1 WHERE id = $2`, r, rt.ID); err != nil {
			return nil, fmt.Errorf("assign review task %s to %s: %w", rt.ID, r, err)
		}
		if err := LogChange(tx, "task", rt.ID, eventID,
			map[string]string{"field": "assignee", "old": "", "new": r}); err != nil {
			return nil, err
		}
		// insertEdge: a fresh review task waits for nothing, so it closes no loop.
		if err := insertEdge(tx, ts, in.Task, rt.ID, "buildDependsOn", "manual", eventID); err != nil {
			return nil, err
		}
	}
	var props map[string]any
	if in.Reason != "" {
		props = map[string]any{"wl:reason": in.Reason}
	}
	if err := recordReviewEvent(tx, ts, "wl:ReviewOpened", iri.CURIE(iri.Review(id)), actorID, eventID, props); err != nil {
		return nil, err
	}
	return getReview(context.Background(), tx, id)
}

// IsChangeReview reports whether review id is of a change, or ErrNotFound. It is
// what a route needs to decide the task half of its permission.
func (s *Store) IsChangeReview(ctx context.Context, id int64) (bool, error) {
	r, err := reviewRow(ctx, s.db, id)
	return err == nil && r.IsChange(), err
}

// ReviewForTask returns the open review over taskID, or ErrNotFound.
func (s *Store) ReviewForTask(ctx context.Context, taskID string) (*model.Review, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM reviews WHERE task_id = $1 AND closed_at IS NULL`, taskID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("open review of task %s: %w", taskID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read review of task %s: %w", taskID, err)
	}
	return getReview(ctx, s.db, id)
}

// assignReviewTasks gives each reviewer one open review task about docID
// (WL-REQ-1778). A reviewer who holds one keeps it; otherwise an unassigned
// draft or ready review task about the document (the doc-lifecycle
// subscriber's) is adopted, and only then is a new one minted.
func assignReviewTasks(tx *sql.Tx, now time.Time, reviewID, docID int64, project string, reviewers []string, actorID string, eventID int64) error {
	closed := slices.Collect(maps.Keys(deliveredStateSet))
	var ref string
	if err := tx.QueryRow(
		`SELECT p.key || '-' || upper(d.kind) || '-' || coalesce(d.number, 0)
		   FROM docs d JOIN projects p ON p.id = d.project_id WHERE d.id = $1`, docID).Scan(&ref); err != nil {
		return fmt.Errorf("read doc %d: %w", docID, err)
	}
	for _, r := range reviewers {
		var held bool
		if err := tx.QueryRow(
			`SELECT EXISTS (SELECT 1 FROM tasks WHERE about_doc = $1 AND kind = 'review'
			   AND assignee = $2 AND deleted_at IS NULL AND NOT (state = ANY($3)))`,
			docID, r, closed).Scan(&held); err != nil {
			return fmt.Errorf("read review tasks of doc %d: %w", docID, err)
		}
		if held {
			continue
		}
		var taskID string
		err := tx.QueryRow(
			`UPDATE tasks SET assignee = $1, updated_at = $3 WHERE id = (
			   SELECT id FROM tasks WHERE about_doc = $2 AND kind = 'review' AND assignee IS NULL
			      AND state IN ('draft', 'ready') AND deleted_at IS NULL
			    ORDER BY created_at, id LIMIT 1 FOR UPDATE)
			 RETURNING id`, r, docID, now).Scan(&taskID)
		if errors.Is(err, sql.ErrNoRows) {
			task, cerr := CreateTask(tx, now, TaskInput{
				ProjectID: project,
				Kind:      "review",
				Priority:  "medium",
				Title:     fmt.Sprintf("Review %s", ref),
				Body:      fmt.Sprintf("Review %d over %s is open. Read it with `lode review show %d`.\n", reviewID, ref, reviewID),
				AboutDoc:  docID,
				CreatedBy: actorID,
			}, eventID)
			if cerr != nil {
				return cerr
			}
			taskID = task.ID
			_, err = tx.Exec(`UPDATE tasks SET assignee = $1 WHERE id = $2`, r, taskID)
		}
		if err != nil {
			return fmt.Errorf("assign review task of doc %d to %s: %w", docID, r, err)
		}
		if err := LogChange(tx, "task", taskID, eventID,
			map[string]string{"field": "assignee", "old": "", "new": r}); err != nil {
			return err
		}
	}
	return nil
}

// reviewAuthor is the actor whose replies carry role author: a document's
// owner; for a task's change, the task's active lease holder, else its assignee,
// else ""; for a pull request with no task, the actor its GitHub author is, else "".
func reviewAuthor(tx *sql.Tx, r *model.Review) (string, error) {
	var author string
	var err error
	switch {
	case r.Doc != 0:
		err = tx.QueryRow(`SELECT coalesce(owner, '') FROM docs WHERE id = $1`, r.Doc).Scan(&author)
	case r.PRNumber != 0:
		err = tx.QueryRow(
			`SELECT coalesce((SELECT a.id FROM github_pull_requests pr
			                    JOIN actors a ON lower(a.github_username) = lower(pr.author)
			                   WHERE pr.repo = $1 AND pr.number = $2 LIMIT 1), '')`, r.PRRepo, r.PRNumber).Scan(&author)
	default:
		err = tx.QueryRow(
			`SELECT coalesce((SELECT actor_id FROM leases WHERE task_id = t.id AND released_at IS NULL), t.assignee, '')
			   FROM tasks t WHERE t.id = $1`, r.Task).Scan(&author)
	}
	if err != nil {
		return "", fmt.Errorf("read author of review %d: %w", r.ID, err)
	}
	return author, nil
}

const reviewColumns = `r.id, r.subject, coalesce(r.task_id, ''), coalesce(r.pr_repo, ''), coalesce(r.pr_number, 0),
	coalesce(r.doc_id, 0), coalesce(r.rule_id, 0), r.state, r.base_ref, r.round, r.opened_by, r.opened_at, r.closed_at`

func scanReviewRow(row rowScanner) (*model.Review, error) {
	var r model.Review
	if err := row.Scan(&r.ID, &r.Subject, &r.Task, &r.PRRepo, &r.PRNumber, &r.Doc, &r.Rule,
		&r.State, &r.BaseRef, &r.Round, &r.OpenedBy, &r.OpenedAt, &r.ClosedAt); err != nil {
		return nil, err
	}
	return &r, nil
}

// reviewRoster is the review's reviewer set: doc_reviewers for a document,
// task_reviewers for a task's change, in assignment order. A pull request with
// no task has none.
func reviewRoster(ctx context.Context, db rowsQueryer, r *model.Review) ([]string, error) {
	q := `SELECT actor_id FROM doc_reviewers WHERE doc_id = $1 ORDER BY assigned_at, actor_id`
	var arg any = r.Doc
	if r.IsChange() {
		q = `SELECT actor_id FROM task_reviewers WHERE task_id = $1 ORDER BY assigned_at, actor_id`
		arg = r.Task
	}
	rows, err := db.QueryContext(ctx, q, arg)
	if err != nil {
		return nil, fmt.Errorf("load roster of review %d: %w", r.ID, err)
	}
	return collectRows(rows, fmt.Sprintf("load roster of review %d", r.ID), scanString)
}

// describeReviews fills in what each review's row holds only as ids: the
// project, name and address of its subject, its roster, and the names of the
// people on it.
func describeReviews(ctx context.Context, db rowsQueryer, reviews []*model.Review) error {
	if len(reviews) == 0 {
		return nil
	}
	byID := make(map[int64]*model.Review, len(reviews))
	ids := make([]int64, 0, len(reviews))
	for _, r := range reviews {
		r.Reviewers = []string{}
		byID[r.ID] = r
		ids = append(ids, r.ID)
	}
	rows, err := db.QueryContext(ctx,
		`SELECT r.id, coalesce(t.project_id, d.project_id, ru.project_id, m.project_id, ''), coalesce(p.key, ''),
		        coalesce(t.title, d.title, rv.heading, pr.title, ''), coalesce(d.kind, ''), coalesce(d.number, 0),
		        coalesce(ru.kind, ''), coalesce(ru.number, 0), coalesce(pr.url, ''), coalesce(o.display_name, '')
		   FROM reviews r
		   LEFT JOIN tasks t ON t.id = r.task_id
		   LEFT JOIN docs d ON d.id = r.doc_id
		   LEFT JOIN rules ru ON ru.id = r.rule_id
		   LEFT JOIN rule_versions rv ON rv.rule_id = ru.id AND rv.version = ru.version
		   LEFT JOIN project_repos m ON m.repo = r.pr_repo
		   LEFT JOIN github_pull_requests pr ON pr.repo = r.pr_repo AND pr.number = r.pr_number
		   LEFT JOIN projects p ON p.id = coalesce(t.project_id, d.project_id, ru.project_id, m.project_id)
		   LEFT JOIN actors o ON o.id = r.opened_by
		  WHERE r.id = ANY($1)`, ids)
	if err != nil {
		return fmt.Errorf("name review subjects: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, ruleNumber int64
		var project, key, title, docKind, ruleKind, pullURL, openedBy string
		var docNumber int
		if err := rows.Scan(&id, &project, &key, &title, &docKind, &docNumber, &ruleKind, &ruleNumber, &pullURL, &openedBy); err != nil {
			return fmt.Errorf("name review subjects: %w", err)
		}
		r := byID[id]
		r.Project, r.SubjectTitle, r.OpenedByName = project, title, openedBy
		switch {
		case r.Task != "":
			r.SubjectRef, r.SubjectURL = r.Task, "/tasks/"+r.Task
		case r.Doc != 0:
			d := model.Doc{ID: r.Doc, Project: project, ProjectKey: key, Kind: docKind, Number: docNumber}
			r.SubjectRef, r.SubjectURL = d.FormatRef(), model.DocCanonicalURL(d)
		case r.PRNumber != 0:
			r.SubjectRef, r.SubjectURL = fmt.Sprintf("%s#%d", r.PRRepo, r.PRNumber), pullURL
		case r.Rule != 0:
			r.SubjectRef = designdoc.FormatRuleRef(key, ruleNumber, ruleKind)
			r.SubjectURL = "/projects/" + project + "/rule/" + strconv.FormatInt(ruleNumber, 10)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("name review subjects: %w", err)
	}

	roster, err := db.QueryContext(ctx,
		`SELECT r.id, x.actor_id, coalesce(nullif(a.display_name, ''), x.actor_id)
		   FROM reviews r
		   JOIN LATERAL (SELECT actor_id, assigned_at FROM doc_reviewers WHERE doc_id = r.doc_id
		      UNION ALL SELECT actor_id, assigned_at FROM task_reviewers WHERE task_id = r.task_id) x ON true
		   LEFT JOIN actors a ON a.id = x.actor_id
		  WHERE r.id = ANY($1)
		  ORDER BY r.id, x.assigned_at, x.actor_id`, ids)
	if err != nil {
		return fmt.Errorf("load review rosters: %w", err)
	}
	defer roster.Close()
	for roster.Next() {
		var id int64
		var actor, name string
		if err := roster.Scan(&id, &actor, &name); err != nil {
			return fmt.Errorf("load review rosters: %w", err)
		}
		byID[id].Reviewers = append(byID[id].Reviewers, actor)
		byID[id].ReviewerNames = append(byID[id].ReviewerNames, name)
	}
	if err := roster.Err(); err != nil {
		return fmt.Errorf("load review rosters: %w", err)
	}
	return nil
}

// GetReview returns one review with its roster, threads (each with its
// messages) and rounds, and for an open review of a change its pull requests and
// gate. A missing review is ErrNotFound.
func (s *Store) GetReview(ctx context.Context, id int64) (*model.Review, error) {
	return getReview(ctx, s.db, id)
}

// reviewRow reads a review's row alone.
func reviewRow(ctx context.Context, db rowsQueryer, id int64) (*model.Review, error) {
	r, err := scanReviewRow(db.QueryRowContext(ctx, `SELECT `+reviewColumns+` FROM reviews r WHERE r.id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("review %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get review %d: %w", id, err)
	}
	return r, nil
}

func getReview(ctx context.Context, db rowsQueryer, id int64) (*model.Review, error) {
	r, err := reviewRow(ctx, db, id)
	if err != nil {
		return nil, err
	}
	if err := describeReviews(ctx, db, []*model.Review{r}); err != nil {
		return nil, err
	}
	if err := db.QueryRowContext(ctx,
		`SELECT coalesce((SELECT payload->>'wl:reason' FROM events
		   WHERE type = 'wl:ReviewOpened' AND payload->>'wl:subject' = $1 AND payload->>'wl:reason' IS NOT NULL
		   ORDER BY id LIMIT 1), '')`,
		iri.CURIE(iri.Review(id))).Scan(&r.Reason); err != nil {
		return nil, fmt.Errorf("read reason of review %d: %w", id, err)
	}
	if r.Threads, err = reviewThreads(ctx, db, id); err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx,
		`SELECT r.review_id, r.round, r.actor_id, r.client, r.base_ref, r.focused, r.overall_note, r.verdict, r.submitted_at,
		        coalesce(r.needs_person, '{}')::text, r.self_review, `+roundHeads("r")+`
		   FROM review_rounds r WHERE r.review_id = $1 ORDER BY r.round`, id)
	if err != nil {
		return nil, fmt.Errorf("load rounds of review %d: %w", id, err)
	}
	r.Rounds, err = collectRows(rows, fmt.Sprintf("load rounds of review %d", id), func(row rowScanner) (model.ReviewRound, error) {
		var rd model.ReviewRound
		var needs string
		var heads []byte
		err := row.Scan(&rd.Review, &rd.Round, &rd.Actor, &rd.Client, &rd.BaseRef, &rd.Focused,
			&rd.OverallNote, &rd.Verdict, &rd.SubmittedAt, &needs, &rd.SelfReview, &heads)
		if err != nil {
			return rd, err
		}
		if rd.NeedsPerson, err = scanTextArray(needs); err != nil {
			return rd, err
		}
		return rd, json.Unmarshal(heads, &rd.Heads)
	})
	if err != nil {
		return r, err
	}
	if _, err := fillGates(ctx, db, []*model.Review{r}); err != nil {
		return nil, err
	}
	if r.Guide, err = latestGuide(ctx, db, r.ID, r.Round); errors.Is(err, ErrNotFound) {
		r.Guide, err = nil, nil
	}
	return r, err
}

// reviewThreads loads a review's threads in creation order, each with its
// messages in seq order.
func reviewThreads(ctx context.Context, db rowsQueryer, reviewID int64) ([]model.ReviewThread, error) {
	return threadsWhere(ctx, db, `t.review_id = $1`, reviewID)
}

// ListReviews lists reviews newest-opened last, without threads or rounds.
// Project keeps the reviews of that project's own subjects, a pull request with
// no task by its repository; Reviewer keeps the reviews whose roster names that
// actor; Open keeps the reviews not yet closed.
// An open review of a change comes with its pull requests and gate.
func (s *Store) ListReviews(ctx context.Context, p model.ReviewListParams) ([]model.Review, error) {
	return s.listReviews(ctx, p, nil)
}

// WaitingReviews is ListReviews for the open change reviews that need a verdict
// from actorID on their current heads: person says whether a human acts in their
// own session (WL-RULE-1321).
func (s *Store) WaitingReviews(ctx context.Context, p model.ReviewListParams, actorID string, person bool) ([]model.Review, error) {
	return s.listReviews(ctx, p, func(c *GateChange) (bool, error) {
		return c.waitsFor(ctx, s.db, actorID, person)
	})
}

func (s *Store) listReviews(ctx context.Context, p model.ReviewListParams, keep func(*GateChange) (bool, error)) ([]model.Review, error) {
	var conds []string
	var args []any
	add := func(cond string, arg any) {
		args = append(args, arg)
		conds = append(conds, strings.ReplaceAll(cond, "$?", "$"+strconv.Itoa(len(args))))
	}
	if p.Project != "" {
		add(`EXISTS (SELECT 1 FROM tasks x WHERE x.id = r.task_id AND x.project_id = $?
		   UNION ALL SELECT 1 FROM docs x WHERE x.id = r.doc_id AND x.project_id = $?
		   UNION ALL SELECT 1 FROM rules x WHERE x.id = r.rule_id AND x.project_id = $?
		   UNION ALL SELECT 1 FROM project_repos x WHERE x.repo = r.pr_repo AND x.project_id = $?)`, p.Project)
	}
	if p.Subject != "" {
		add(`r.subject = $?`, p.Subject)
	}
	if p.State != "" {
		add(`r.state = $?`, p.State)
	}
	if p.Reviewer != "" {
		add(`(EXISTS (SELECT 1 FROM doc_reviewers x WHERE x.doc_id = r.doc_id AND x.actor_id = $?)
		   OR EXISTS (SELECT 1 FROM task_reviewers x WHERE x.task_id = r.task_id AND x.actor_id = $?))`, p.Reviewer)
	}
	if p.Open {
		conds = append(conds, `r.closed_at IS NULL`)
	}
	q := `SELECT ` + reviewColumns + ` FROM reviews r`
	if len(conds) > 0 {
		q += ` WHERE ` + strings.Join(conds, " AND ")
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY r.opened_at, r.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list reviews: %w", err)
	}
	out, err := collectRows(rows, "list reviews", byValue(scanReviewRow))
	if err != nil {
		return nil, err
	}
	refs := make([]*model.Review, len(out))
	for i := range out {
		refs[i] = &out[i]
	}
	changes, err := fillGates(ctx, s.db, refs)
	if err != nil {
		return nil, err
	}
	if keep != nil {
		// ponytail: up to three small queries per review that may be waiting.
		var kept []model.Review
		for _, r := range out {
			c := changes[r.ID]
			if c == nil {
				continue
			}
			ok, err := keep(c)
			if err != nil {
				return nil, err
			}
			if ok {
				kept = append(kept, r)
			}
		}
		out, refs = kept, make([]*model.Review, len(kept))
	}
	for i := range out {
		refs[i] = &out[i]
	}
	return out, describeReviews(ctx, s.db, refs)
}

// ReviewEvents reads what review id gained after message seq after: its
// messages with a higher seq and their threads, plus threads resolved at or
// after that message's created_at. No column records when a thread's status
// changed in seq order, so the status arm compares times; a resolve in the
// same second as message after can come back more than once.
func (s *Store) ReviewEvents(ctx context.Context, id, after int64) (*model.ReviewEvents, error) {
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM reviews WHERE id = $1)`, id).Scan(&exists); err != nil {
		return nil, fmt.Errorf("read review %d: %w", id, err)
	}
	if !exists {
		return nil, fmt.Errorf("review %d: %w", id, ErrNotFound)
	}
	threads, err := threadsWhere(ctx, s.db, `t.review_id = $1 AND (
		EXISTS (SELECT 1 FROM review_messages m WHERE m.thread_id = t.id AND m.seq > $2)
		OR t.resolved_at >= (SELECT created_at FROM review_messages WHERE review_id = $1 AND seq = $2))`, id, after)
	if err != nil {
		return nil, err
	}
	ev := &model.ReviewEvents{After: after, Threads: nonNil(threads), Messages: []model.ReviewMessage{}}
	for i := range ev.Threads {
		for _, m := range ev.Threads[i].Messages {
			if int64(m.Seq) > after {
				ev.Messages = append(ev.Messages, m)
				ev.After = max(ev.After, int64(m.Seq))
			}
		}
		ev.Threads[i].Messages = nil
	}
	slices.SortFunc(ev.Messages, func(a, b model.ReviewMessage) int { return a.Seq - b.Seq })
	return ev, nil
}

// SetTaskReviewers replaces a task's reviewer roster with reviewers
// (WL-REQ-1322). Every reviewer must be an existing actor and the task must
// not be closed. Reads return the roster in assignment order, so each insert
// is stamped a microsecond after the one before it.
func SetTaskReviewers(tx *sql.Tx, now time.Time, taskID, actorID string, reviewers []string, eventID int64) error {
	var closed bool
	err := tx.QueryRow(`SELECT `+taskClosed("t")+` FROM tasks t WHERE t.id = $1 FOR UPDATE`, taskID).Scan(&closed)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("task %s: %w", taskID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("look up task %s: %w", taskID, err)
	}
	if closed {
		return fmt.Errorf("task %s is closed; its reviewers cannot change: %w", taskID, ErrInvalidInput)
	}
	for _, r := range reviewers {
		if err := checkActorExists(tx, r); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM task_reviewers WHERE task_id = $1`, taskID); err != nil {
		return fmt.Errorf("clear reviewers for task %s: %w", taskID, err)
	}
	for i, r := range reviewers {
		if _, err := tx.Exec(
			`INSERT INTO task_reviewers (task_id, actor_id, assigned_at) VALUES ($1, $2, $3)
			 ON CONFLICT DO NOTHING`,
			taskID, r, now.UTC().Add(time.Duration(i)*time.Microsecond)); err != nil {
			return fmt.Errorf("assign reviewer %s to task %s: %w", r, taskID, err)
		}
	}
	return nil
}

// taskReviewers is a task's reviewer roster in assignment order.
func taskReviewers(ctx context.Context, db rowsQueryer, taskID string) ([]string, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT actor_id FROM task_reviewers WHERE task_id = $1 ORDER BY assigned_at, actor_id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("load reviewers for task %s: %w", taskID, err)
	}
	return collectRows(rows, "load reviewers for task "+taskID, scanString)
}

// TaskReviewers reads a task's reviewer roster.
func (s *Store) TaskReviewers(ctx context.Context, taskID string) ([]string, error) {
	return taskReviewers(ctx, s.db, taskID)
}
