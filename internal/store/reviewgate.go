// reviewgate.go reads what the change review gate decides on (WL-REQ-1777): the
// open pull requests of a change, the verdicts and open requests of its review,
// and what the projects involved ask for. The decision itself is
// internal/review's, taken again on every read.
package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/review"
)

// GateActorID is the service actor that opens the reviews nobody else opened.
const GateActorID = "worklode"

// GatePull is one open pull request with what its repository's project asks for.
type GatePull struct {
	model.ReviewPull
	Task string
	// Mode and Agent are the project's review_gate and review_agent.
	Mode      string
	Agent     string
	UpdatedAt time.Time
	QueuedAt  *time.Time
}

func (p GatePull) key() prKey { return prKey{p.Repo, p.Number} }

type prKey struct {
	repo   string
	number int64
}

// GateChange is one change: the open pull requests of a task, or one pull
// request with no task, and the open review of it.
type GateChange struct {
	review.Change
	Task     string
	PR       model.ReviewHead // Repo and Number alone, set when Task is empty
	Open     []GatePull
	Review   *model.Review // the row alone; nil when no review is open
	fallback string        // the mode of a change with no open pull request
}

// Subject names the change for a person.
func (c *GateChange) Subject() string {
	if c.Task != "" {
		return "task " + c.Task
	}
	return fmt.Sprintf("%s#%d", c.PR.Repo, c.PR.Number)
}

// setPulls sets the open pull requests, and from their projects the mode and the
// reviewer agents. The strictest project decides for the whole change, because
// its pull requests are only right together. An agent may decide when every
// project that strict names one.
func (c *GateChange) setPulls(pulls []GatePull) {
	c.Open, c.Pulls = pulls, nil
	c.Mode = cmp.Or(c.fallback, review.GateOff)
	if len(pulls) > 0 {
		c.Mode = review.GateOff
	}
	for _, p := range pulls {
		c.Pulls = append(c.Pulls, p.ReviewHead)
		c.Mode = review.StricterGate(c.Mode, p.Mode)
	}
	agents := map[string]bool{}
	for _, p := range pulls {
		if p.Mode == c.Mode {
			agents[p.Agent] = true
		}
	}
	c.Agents = nil
	if !agents[""] {
		c.Agents = slices.Sorted(maps.Keys(agents))
	}
}

// Gated reports whether the change needs a verdict: its project has the review
// gate in advisory or enforce.
func (c *GateChange) Gated() bool { return c.Mode != review.GateOff }

const gatePullColumns = `pr.repo, pr.number, coalesce(pr.head_sha, ''), coalesce(pr.base_ref, ''), coalesce(pr.title, ''),
	coalesce(pr.url, ''), coalesce(pr.author, ''), pr.draft, coalesce(pr.task_id, ''),
	coalesce(p.settings->>'review_gate', 'off'), coalesce(p.settings->>'review_agent', ''), pr.updated_at, pr.queued_at`

// gatePulls reads the open pull requests matching where, in the repositories a
// project has. A repository no project has any more sends no deliveries, so its
// rows say nothing about now.
func gatePulls(ctx context.Context, db rowsQueryer, where string, args ...any) ([]GatePull, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT `+gatePullColumns+`
		   FROM github_pull_requests pr
		   JOIN project_repos m ON m.repo = pr.repo JOIN projects p ON p.id = m.project_id
		  WHERE pr.state = 'open' AND (`+where+`) ORDER BY pr.repo, pr.number`, args...)
	if err != nil {
		return nil, fmt.Errorf("read open pull requests: %w", err)
	}
	return collectRows(rows, "read open pull requests", func(r rowScanner) (GatePull, error) {
		var p GatePull
		var updated, queued sql.NullTime
		err := r.Scan(&p.Repo, &p.Number, &p.HeadSHA, &p.BaseRef, &p.Title, &p.URL, &p.Author, &p.Draft, &p.Task,
			&p.Mode, &p.Agent, &updated, &queued)
		p.UpdatedAt = updated.Time.UTC()
		if queued.Valid {
			t := queued.Time.UTC()
			p.QueuedAt = &t
		}
		return p, err
	})
}

// gateOfReviews loads the change each of the open change reviews is over.
func gateOfReviews(ctx context.Context, db rowsQueryer, reviews []*model.Review) (map[int64]*GateChange, error) {
	out := map[int64]*GateChange{}
	if len(reviews) == 0 {
		return out, nil
	}
	ids := make([]int64, len(reviews))
	for i, r := range reviews {
		ids[i] = r.ID
	}
	pulls, err := gatePulls(ctx, db,
		`EXISTS (SELECT 1 FROM reviews r WHERE r.id = ANY($1)
		          AND (r.task_id = pr.task_id OR (r.pr_repo = pr.repo AND r.pr_number = pr.number)))`, ids)
	if err != nil {
		return nil, err
	}
	byTask, byPR := map[string][]GatePull{}, map[prKey][]GatePull{}
	for _, p := range pulls {
		byPR[p.key()] = []GatePull{p}
		if p.Task != "" {
			byTask[p.Task] = append(byTask[p.Task], p)
		}
	}
	rows, err := db.QueryContext(ctx,
		`SELECT r.id, coalesce(p.settings->>'review_gate', 'off')
		   FROM reviews r
		   LEFT JOIN tasks t ON t.id = r.task_id LEFT JOIN project_repos m ON m.repo = r.pr_repo
		   JOIN projects p ON p.id = coalesce(t.project_id, m.project_id)
		  WHERE r.id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("read review gates: %w", err)
	}
	modes := map[int64]string{}
	if _, err := collectRows(rows, "read review gates", func(r rowScanner) (struct{}, error) {
		var id int64
		var mode string
		err := r.Scan(&id, &mode)
		modes[id] = mode
		return struct{}{}, err
	}); err != nil {
		return nil, err
	}
	for _, r := range reviews {
		c := &GateChange{Task: r.Task, Review: r, fallback: modes[r.ID]}
		if r.Task != "" {
			c.setPulls(byTask[r.Task])
		} else {
			c.PR = model.ReviewHead{Repo: r.PRRepo, Number: r.PRNumber}
			c.setPulls(byPR[prKey{r.PRRepo, r.PRNumber}])
		}
		out[r.ID] = c
	}
	return out, loadVerdicts(ctx, db, slices.Collect(maps.Values(out)))
}

// roundHeads renders the heads of review round alias as a JSON array of
// model.ReviewHead.
func roundHeads(alias string) string {
	return `coalesce((SELECT jsonb_agg(jsonb_build_object('repo', h.repo, 'number', h.pr_number,
	                          'head_sha', h.head_sha, 'base_ref', h.base_ref) ORDER BY h.repo, h.pr_number)
	                   FROM review_round_heads h
	                  WHERE h.review_id = ` + alias + `.review_id AND h.round = ` + alias + `.round), '[]')`
}

// loadVerdicts fills in the verdicts and the open change requests of each
// change's review. A pull request can have a review of its own from before
// Worklode knew its task; what that asks for still holds the change.
func loadVerdicts(ctx context.Context, db rowsQueryer, changes []*GateChange) error {
	byReview := map[int64]*GateChange{}
	byPR := map[prKey][]*GateChange{}
	for _, c := range changes {
		if c.Review != nil {
			byReview[c.Review.ID] = c
		}
		for _, p := range c.Open {
			byPR[p.key()] = append(byPR[p.key()], c)
		}
	}
	ids := slices.Collect(maps.Keys(byReview))
	rows, err := db.QueryContext(ctx,
		`SELECT r.review_id, r.actor_id, r.verdict = 'approved', r.person, r.needs_person IS NOT NULL,
		        coalesce(r.needs_person, '{}')::text, `+roundHeads("r")+`
		   FROM review_rounds r WHERE r.review_id = ANY($1) ORDER BY r.review_id, r.round`, ids)
	if err != nil {
		return fmt.Errorf("read verdicts: %w", err)
	}
	verdicts, err := groupRows(rows, "read verdicts", func(r rowScanner) (int64, review.Verdict, error) {
		var id int64
		var v review.Verdict
		var needs string
		var heads []byte
		if err := r.Scan(&id, &v.Actor, &v.Approved, &v.Person, &v.Judged, &needs, &heads); err != nil {
			return id, v, err
		}
		var err error
		if v.NeedsPerson, err = scanTextArray(needs); err != nil {
			return id, v, err
		}
		return id, v, json.Unmarshal(heads, &v.Heads)
	})
	if err != nil {
		return err
	}
	rows, err = db.QueryContext(ctx,
		`SELECT t.review_id, coalesce(r.pr_repo, ''), coalesce(r.pr_number, 0), count(*)
		   FROM review_threads t JOIN reviews r ON r.id = t.review_id AND r.state <> 'closed' AND r.subject = 'change'
		  WHERE t.status = 'open' AND t.intent = 'change_request' AND (r.id = ANY($1) OR r.pr_number IS NOT NULL)
		  GROUP BY t.review_id, r.pr_repo, r.pr_number`, ids)
	if err != nil {
		return fmt.Errorf("count open change requests: %w", err)
	}
	if _, err := collectRows(rows, "count open change requests", func(r rowScanner) (struct{}, error) {
		var id int64
		var k prKey
		var n int
		if err := r.Scan(&id, &k.repo, &k.number, &n); err != nil {
			return struct{}{}, err
		}
		own := byReview[id]
		if own != nil {
			own.OpenRequests += n
		}
		for _, c := range byPR[k] {
			if c != own {
				c.OpenRequests += n
			}
		}
		return struct{}{}, nil
	}); err != nil {
		return err
	}
	for id, c := range byReview {
		c.Verdicts = verdicts[id]
	}
	return nil
}

// fillGates sets the pulls and the gate of every open change review in reviews,
// and returns the changes by review id.
func fillGates(ctx context.Context, db rowsQueryer, reviews []*model.Review) (map[int64]*GateChange, error) {
	open := slices.DeleteFunc(slices.Clone(reviews), func(r *model.Review) bool {
		return r.Subject != "change" || r.State == "closed"
	})
	changes, err := gateOfReviews(ctx, db, open)
	if err != nil {
		return nil, err
	}
	for _, r := range open {
		c := changes[r.ID]
		g := c.Gate()
		r.Gate = &g
		r.Pulls = nil
		for _, p := range c.Open {
			r.Pulls = append(r.Pulls, p.ReviewPull)
		}
	}
	return changes, nil
}

// OpenChange returns the change that open review id is over, as it is now.
func (s *Store) OpenChange(ctx context.Context, id int64) (*GateChange, error) {
	return openChange(ctx, s.db, id)
}

func openChange(ctx context.Context, db rowsQueryer, id int64) (*GateChange, error) {
	r, err := reviewRow(ctx, db, id)
	if err != nil {
		return nil, err
	}
	if r.Subject != "change" {
		return nil, fmt.Errorf("review %d is of a %s, not of a change: %w", id, r.Subject, ErrInvalidInput)
	}
	if r.State == "closed" {
		return nil, fmt.Errorf("review %d is closed: %w", id, ErrInvalidInput)
	}
	changes, err := gateOfReviews(ctx, db, []*model.Review{r})
	if err != nil {
		return nil, err
	}
	return changes[id], nil
}

// roundBars says what ties an actor to a change (WL-RULE-1321).
type roundBars struct {
	Lease    bool // holds the task's lease
	HadLease bool // held it at some time
	Assignee bool
	Author   bool // opened one of its pull requests
}

// wrote reports whether the change is the actor's own work, as far as Worklode
// can tell.
func (b roundBars) wrote() bool { return b.HadLease || b.Assignee || b.Author }

func changeBars(ctx context.Context, db rowsQueryer, c *GateChange, actorID string) (roundBars, error) {
	var b roundBars
	var login string
	if err := db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM leases WHERE task_id = $1 AND actor_id = $2 AND released_at IS NULL),
		        EXISTS (SELECT 1 FROM leases WHERE task_id = $1 AND actor_id = $2),
		        EXISTS (SELECT 1 FROM tasks WHERE id = $1 AND assignee = $2),
		        coalesce((SELECT github_username FROM actors WHERE id = $2), '')`,
		c.Task, actorID).Scan(&b.Lease, &b.HadLease, &b.Assignee, &login); err != nil {
		return b, fmt.Errorf("read what ties %s to %s: %w", actorID, c.Subject(), err)
	}
	b.Author = login != "" && slices.ContainsFunc(c.Open, func(p GatePull) bool { return strings.EqualFold(p.Author, login) })
	return b, nil
}

// waitsFor reports whether the change needs a verdict from the caller on its
// current heads: from a configured reviewer agent until it has one or a person
// approved, and from a person once only a person can decide.
func (c *GateChange) waitsFor(ctx context.Context, db rowsQueryer, actorID string, person bool) (bool, error) {
	ready := slices.ContainsFunc(c.Open, func(p GatePull) bool { return !p.Draft })
	known := !slices.ContainsFunc(c.Pulls, func(h model.ReviewHead) bool { return h.HeadSHA == "" || h.BaseRef == "" })
	if !c.Gated() || !ready || !known || c.Voted(actorID, person) {
		return false, nil
	}
	state := c.Gate().State
	if !person {
		if state == "approved" || !slices.Contains(c.Agents, actorID) {
			return false, nil
		}
		b, err := changeBars(ctx, db, c, actorID)
		return err == nil && !b.wrote(), err
	}
	b, err := changeBars(ctx, db, c, actorID)
	if err != nil || b.Lease {
		return false, err
	}
	switch state {
	case "needs_person":
		return true, nil
	case "missing", "outdated":
		if len(c.Agents) == 0 {
			return true, nil
		}
		for _, a := range c.Agents {
			b, err := changeBars(ctx, db, c, a)
			if err != nil || b.wrote() {
				return err == nil, err
			}
		}
	}
	return false, nil
}
