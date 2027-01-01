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
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/kg/iri"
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
	// tried is the last try to land it at this head and base branch.
	tried struct{ op, outcome, message, dropped string }
	// heldBy is the unattended run that holds its task, 0 when none does, and
	// atWork is whether an agent of the run is working on it.
	heldBy int64
	atWork bool
	branch string
}

// landing says why the approved pull request p has not merged yet, or "" when
// nothing was tried or nothing stands in its way.
func (p GatePull) landing() string {
	t := p.tried
	switch {
	case p.heldBy != 0 && p.QueuedAt == nil:
		return fmt.Sprintf("Unattended run %d holds its task, and merges it or hands it over", p.heldBy)
	case t.outcome == "" || t.outcome == "cancelled":
		return ""
	case p.QueuedAt != nil:
		return "It is in the merge queue"
	case t.dropped != "":
		return landingDropped(t.dropped)
	case t.outcome == "error":
		return "Worklode could not ask GitHub to merge it, and tries again"
	case t.outcome == "refused":
		return cmp.Or(strings.Join(strings.Fields(t.message), " "), "GitHub refused to merge it")
	case t.outcome == "requested":
		return "Worklode asked GitHub to merge it"
	case t.op == "auto_merge":
		return "GitHub merges it when its checks pass"
	case t.op == "enqueue":
		return "Worklode put it in the merge queue"
	}
	return "" // it has merged, and GitHub's delivery is on its way
}

// LandingDisarmed is why a landing stopped when somebody turned auto-merge off. The
// other reasons are GitHub's own, for taking a pull request out of the merge queue.
const LandingDisarmed = "auto_merge_disabled"

// LandingDropUnknown is GitHub's reason when it has none, and the one of a drop that
// only the sync saw.
const LandingDropUnknown = "UNKNOWN_REMOVAL_REASON"

// landingDropped says for a person why GitHub no longer lands a pull request.
// Worklode does not ask again for the same commit.
func landingDropped(reason string) string {
	switch reason {
	case LandingDisarmed:
		return "Auto-merge was turned off on GitHub. Turn it on again or merge it there"
	case "MANUAL":
		return "It was taken out of the merge queue on GitHub. Add it again there"
	case "CI_FAILURE":
		return "It left the merge queue because its checks failed there"
	case "CI_TIMEOUT":
		return "It left the merge queue because its checks took too long there"
	case "MERGE_CONFLICT":
		return "It left the merge queue because of merge conflicts"
	}
	return "It left the merge queue without merging"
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
	// threads says of each open change_request thread who asks, and where.
	threads []model.GateRequest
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
	coalesce(p.settings->>'review_gate', 'off'), coalesce(p.settings->>'review_agent', ''), pr.updated_at, pr.queued_at,
	coalesce(l.op, ''), coalesce(l.outcome, ''), coalesce(l.message, ''), coalesce(l.dropped, ''),
	coalesce(h.run_id, 0), coalesce(h.state = 'working', false), pr.head_ref`

// gatePulls reads the open pull requests matching where, in the repositories a
// project has. A repository no project has any more sends no deliveries, so its
// rows say nothing about now.
func gatePulls(ctx context.Context, db rowsQueryer, where string, args ...any) ([]GatePull, error) {
	return pullsIn(ctx, db, "open", where, args...)
}

// pullsIn reads those in another state.
func pullsIn(ctx context.Context, db rowsQueryer, state, where string, args ...any) ([]GatePull, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT `+gatePullColumns+`
		   FROM github_pull_requests pr
		   JOIN project_repos m ON m.repo = pr.repo JOIN projects p ON p.id = m.project_id
		   LEFT JOIN review_landings l ON l.repo = pr.repo AND l.pr_number = pr.number
		        AND l.head_sha = pr.head_sha AND l.base_ref = pr.base_ref
		   LEFT JOIN LATERAL (`+holdingAttempt+`) h ON true
		  WHERE pr.state = '`+state+`' AND (`+where+`) ORDER BY pr.repo, pr.number`, args...)
	if err != nil {
		return nil, fmt.Errorf("read %s pull requests: %w", state, err)
	}
	return collectRows(rows, "read "+state+" pull requests", func(r rowScanner) (GatePull, error) {
		var p GatePull
		var updated, queued sql.NullTime
		err := r.Scan(&p.Repo, &p.Number, &p.HeadSHA, &p.BaseRef, &p.Title, &p.URL, &p.Author, &p.Draft, &p.Task,
			&p.Mode, &p.Agent, &updated, &queued, &p.tried.op, &p.tried.outcome, &p.tried.message, &p.tried.dropped,
			&p.heldBy, &p.atWork, &p.branch)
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

// threadOnTaskPull matches thread t of review r with the pull requests pr of the
// review's task it can be about: those in its repository that were there when it was
// written. An anchor names the repository with or without the owner.
const threadOnTaskPull = `pr.task_id = r.task_id AND t.repo IN (pr.repo, split_part(pr.repo, '/', 2))
	AND coalesce(pr.opened_at, '-infinity') <= t.created_at`

// loadVerdicts fills in the verdicts and the open change requests of each
// change's review. A pull request can have a review of its own from before
// Worklode knew its task; what that asks for still holds the change. What a person
// decided or asked for on a pull request goes with it, whichever review they did it
// in, closed or not: a new task or a new review does not lose it. The reviewer agent
// reads the change again there. So does the last word of the unattended runs on a pull
// request (loadRunReasons).
func loadVerdicts(ctx context.Context, db rowsQueryer, changes []*GateChange) error {
	byReview := map[int64]*GateChange{}
	byPR := map[string][]*GateChange{}
	keys := []string{}
	for _, c := range changes {
		if c.Review != nil {
			byReview[c.Review.ID] = c
		}
		for _, p := range c.Open {
			key := p.key().String()
			byPR[key] = append(byPR[key], c)
			keys = append(keys, key)
		}
	}
	ids := slices.Collect(maps.Keys(byReview))
	rows, err := db.QueryContext(ctx,
		`SELECT r.review_id, r.actor_id, r.verdict = 'approved', r.person, r.needs_person IS NOT NULL,
		        coalesce(r.needs_person, '{}')::text, r.submitted_at, `+roundHeads("r")+`
		   FROM review_rounds r
		  WHERE r.review_id = ANY($1) OR (r.person AND (r.review_id, r.round) IN (
		          SELECT h.review_id, h.round FROM review_round_heads h WHERE h.repo || '#' || h.pr_number = ANY($2)))
		  ORDER BY r.submitted_at, r.review_id, r.round`, ids, keys)
	if err != nil {
		return fmt.Errorf("read verdicts: %w", err)
	}
	if _, err := collectRows(rows, "read verdicts", func(r rowScanner) (struct{}, error) {
		var id int64
		var v review.Verdict
		var needs string
		var heads []byte
		if err := r.Scan(&id, &v.Actor, &v.Approved, &v.Person, &v.Judged, &needs, &v.At, &heads); err != nil {
			return struct{}{}, err
		}
		v.Review = id
		var err error
		if v.NeedsPerson, err = scanTextArray(needs); err != nil {
			return struct{}{}, err
		}
		if err := json.Unmarshal(heads, &v.Heads); err != nil {
			return struct{}{}, err
		}
		about := map[*GateChange]bool{}
		if own := byReview[id]; own != nil {
			about[own] = true
		}
		if v.Person {
			for _, h := range v.Heads {
				for _, c := range byPR[prKey{h.Repo, h.Number}.String()] {
					about[c] = true
				}
			}
		}
		for c := range about {
			c.Verdicts = append(c.Verdicts, v)
		}
		return struct{}{}, nil
	}); err != nil {
		return err
	}
	rows, err = db.QueryContext(ctx,
		`SELECT t.review_id,
		        CASE WHEN r.state <> 'closed' OR a.kind = 'human' THEN coalesce(r.pr_repo || '#' || r.pr_number, '') ELSE '' END,
		        CASE WHEN a.kind = 'human' THEN ARRAY(
		          SELECT h.repo || '#' || h.pr_number FROM review_round_heads h
		           WHERE h.review_id = r.id AND t.repo IN (h.repo, split_part(h.repo, '/', 2))
		          UNION
		          SELECT pr.repo || '#' || pr.number FROM github_pull_requests pr WHERE `+threadOnTaskPull+`) ELSE '{}' END::text,
		        a.id, a.kind = 'human', coalesce((SELECT max(m.created_at) FROM review_messages m
		                                           WHERE m.thread_id = t.id AND m.actor_id = t.author_id), t.created_at)
		   FROM review_threads t JOIN reviews r ON r.id = t.review_id AND r.subject = 'change' JOIN actors a ON a.id = t.author_id
		  WHERE t.status = 'open' AND t.intent = 'change_request'
		    AND (r.id = ANY($1) OR r.pr_repo || '#' || r.pr_number = ANY($2)
		         OR r.task_id IN (SELECT pr.task_id FROM github_pull_requests pr WHERE pr.repo || '#' || pr.number = ANY($2))
		         OR EXISTS (
		          SELECT 1 FROM review_round_heads h WHERE h.review_id = r.id AND h.repo || '#' || h.pr_number = ANY($2)))
		  ORDER BY t.review_id, t.id`, ids, keys)
	if err != nil {
		return fmt.Errorf("read open change requests: %w", err)
	}
	_, err = collectRows(rows, "read open change requests", func(r rowScanner) (struct{}, error) {
		var id int64
		var subject, named string
		var ask model.GateRequest
		if err := r.Scan(&id, &subject, &named, &ask.By, &ask.Person, &ask.At); err != nil {
			return struct{}{}, err
		}
		ask.Review = id
		prs, err := scanTextArray(named)
		if err != nil {
			return struct{}{}, err
		}
		own, holds := byReview[id], map[*GateChange]bool{}
		if own != nil {
			holds[own] = true
		}
		for _, key := range append(prs, subject) {
			for _, c := range byPR[key] {
				holds[c] = true
			}
		}
		for c := range holds {
			c.OpenRequests++
			c.threads = append(c.threads, ask)
			if c != own && !slices.Contains(c.OpenIn, id) {
				c.OpenIn = append(c.OpenIn, id)
			}
		}
		return struct{}{}, nil
	})
	if err != nil {
		return err
	}
	return loadRunReasons(ctx, db, changes)
}

// fillGates sets the pulls and the gate of every open change review in reviews,
// and returns the changes by review id.
func fillGates(ctx context.Context, db rowsQueryer, reviews []*model.Review) (map[int64]*GateChange, error) {
	open := slices.DeleteFunc(slices.Clone(reviews), func(r *model.Review) bool {
		return !r.IsChange() || r.State == "closed"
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
			if g.State == "approved" && p.Mode == review.GateEnforce && !p.Draft {
				p.Landing = p.landing()
			}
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
	if !r.IsChange() {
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

// changesOf groups pulls, which must hold every open pull request of each change,
// into changes with their open reviews and verdicts. left are the open reviews of
// a pull request that belongs to a task by now, by that task's change.
func changesOf(ctx context.Context, db rowsQueryer, pulls []GatePull) (changes []*GateChange, left map[*GateChange][]*model.Review, err error) {
	byTask, byPR := map[string]*GateChange{}, map[prKey]*GateChange{}
	open := map[*GateChange][]GatePull{}
	var tasks, keys []string
	for _, p := range pulls {
		c := byTask[p.Task]
		if p.Task == "" || c == nil {
			c = &GateChange{Task: p.Task}
			if p.Task == "" {
				c.PR = model.ReviewHead{Repo: p.Repo, Number: p.Number}
			} else {
				byTask[p.Task] = c
				tasks = append(tasks, p.Task)
			}
			changes = append(changes, c)
		}
		byPR[p.key()] = c
		keys = append(keys, p.key().String())
		open[c] = append(open[c], p)
	}
	for _, c := range changes {
		c.setPulls(open[c])
	}
	left = map[*GateChange][]*model.Review{}
	if len(changes) == 0 {
		return changes, left, nil
	}
	rows, err := db.QueryContext(ctx,
		`SELECT `+reviewColumns+` FROM reviews r
		  WHERE r.subject = 'change' AND r.state <> 'closed'
		    AND (r.task_id = ANY($1) OR r.pr_repo || '#' || r.pr_number = ANY($2)) ORDER BY r.id`, nonNil(tasks), keys)
	if err != nil {
		return nil, nil, fmt.Errorf("read open change reviews: %w", err)
	}
	reviews, err := collectRows(rows, "read open change reviews", scanReviewRow)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range reviews {
		if r.Task != "" {
			byTask[r.Task].Review = r
			continue
		}
		c := byPR[prKey{r.PRRepo, r.PRNumber}]
		if c.Task == "" {
			c.Review = r
		} else {
			left[c] = append(left[c], r)
		}
	}
	return changes, left, loadVerdicts(ctx, db, changes)
}

func (k prKey) String() string { return k.repo + "#" + strconv.FormatInt(k.number, 10) }

// gatedChanges matches every open pull request of the changes that have one in a
// repository whose project has the gate on.
const gatedChanges = `CASE WHEN pr.task_id IS NULL THEN coalesce(p.settings->>'review_gate', 'off') <> 'off'
	ELSE pr.task_id IN (SELECT x.task_id FROM github_pull_requests x
	                      JOIN project_repos xm ON xm.repo = x.repo JOIN projects xp ON xp.id = xm.project_id
	                     WHERE x.state = 'open' AND x.task_id IS NOT NULL
	                       AND coalesce(xp.settings->>'review_gate', 'off') <> 'off') END`

// GateOfPull is the gate of the change the open pull request number of repo is
// part of, with the mode of that repository's own project.
func (s *Store) GateOfPull(ctx context.Context, repo string, number int64) (*model.ReviewGate, error) {
	c, p, err := changeOfPull(ctx, s.db, repo, number)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return &model.ReviewGate{Mode: review.GateOff, State: "missing", Summary: "No open pull request"}, nil
	}
	g := c.Gate()
	g.Mode = p.Mode
	return &g, nil
}

// changeOfPull reads the change an open pull request is part of, or nil when it is
// not open or its repository has no project.
func changeOfPull(ctx context.Context, db rowsQueryer, repo string, number int64) (*GateChange, GatePull, error) {
	pulls, err := gatePulls(ctx, db,
		`(pr.repo = $1 AND pr.number = $2)
		 OR pr.task_id = (SELECT task_id FROM github_pull_requests WHERE repo = $1 AND number = $2)`, repo, number)
	if err != nil {
		return nil, GatePull{}, err
	}
	i := slices.IndexFunc(pulls, func(p GatePull) bool { return p.Repo == repo && p.Number == number })
	if i < 0 {
		return nil, GatePull{}, nil
	}
	changes, _, err := changesOf(ctx, db, pulls)
	if err != nil {
		return nil, GatePull{}, err
	}
	return changes[0], pulls[i], nil
}

// GateWork is one thing the review loop does to the reviews themselves. Exactly
// one of its fields is set.
type GateWork struct {
	Open    *GateChange   // has no review
	Refresh *GateChange   // its review is behind its pull requests or its gate
	Adopt   *model.Review // of a pull request that belongs to a task now
	Close   *model.Review // of a change with nothing left to merge
}

// GateReviewWork lists what the reviews of gated changes need, so that each open
// change has one open review at its newest commit (WL-REQ-1777).
func (s *Store) GateReviewWork(ctx context.Context) (out []GateWork, err error) {
	err = s.snapshot(ctx, func(db rowsQueryer) error {
		out, err = gateReviewWork(ctx, db)
		return err
	})
	return out, err
}

func gateReviewWork(ctx context.Context, db rowsQueryer) ([]GateWork, error) {
	pulls, err := gatePulls(ctx, db, gatedChanges)
	if err != nil {
		return nil, err
	}
	changes, left, err := changesOf(ctx, db, pulls)
	if err != nil {
		return nil, err
	}
	var out []GateWork
	for _, c := range changes {
		for _, r := range left[c] {
			// With an open review of the task, one that holds the change stays.
			if c.Review == nil || !slices.Contains(c.OpenIn, r.ID) {
				out = append(out, GateWork{Adopt: r})
			}
		}
		switch {
		case c.newest() == "":
		case c.Review == nil && len(left[c]) == 0:
			out = append(out, GateWork{Open: c})
		case c.Review != nil && (c.behind() || c.Review.State != stateOfGate(c.Gate().State)):
			out = append(out, GateWork{Refresh: c})
		}
	}
	rows, err := db.QueryContext(ctx,
		`SELECT `+reviewColumns+` FROM reviews r
		   LEFT JOIN tasks t ON t.id = r.task_id
		   LEFT JOIN github_pull_requests pr ON pr.repo = r.pr_repo AND pr.number = r.pr_number
		  WHERE r.subject = 'change' AND r.state <> 'closed' AND (pr.state <> 'open' OR t.state = ANY($1))
		  ORDER BY r.id`, slices.Sorted(maps.Keys(deliveredStateSet)))
	if err != nil {
		return nil, fmt.Errorf("read finished change reviews: %w", err)
	}
	finished, err := collectRows(rows, "read finished change reviews", scanReviewRow)
	if err != nil {
		return nil, err
	}
	for _, r := range finished {
		if !slices.ContainsFunc(changes, func(c *GateChange) bool { return c.Review != nil && c.Review.ID == r.ID }) {
			out = append(out, GateWork{Close: r})
		}
	}
	return out, nil
}

// newest is the head of the pull request that moved last, or "" when none has a
// known head. It is the commit a review of the change is said to be at.
func (c *GateChange) newest() string {
	var at GatePull
	for _, p := range c.Open {
		if p.HeadSHA != "" && (at.HeadSHA == "" || p.UpdatedAt.After(at.UpdatedAt)) {
			at = p
		}
	}
	return at.HeadSHA
}

// behind reports whether the review is at a commit none of the change's pull
// requests is at any more.
func (c *GateChange) behind() bool {
	return c.newest() != "" && !slices.ContainsFunc(c.Pulls, func(h model.ReviewHead) bool { return h.HeadSHA == c.Review.BaseRef })
}

// OpenGateReview opens a review of a change nobody opened one for. It asks nobody
// for a review and moves no task: the reviewer agent finds it in its waiting list,
// and whoever opens a review of the task later takes this one over. A change that
// was closed and is open again goes on in the review it had, with the verdicts and
// the requests in it. ErrReviewOpen when somebody was faster.
func OpenGateReview(tx *sql.Tx, now time.Time, c *GateChange, eventID int64) error {
	// Task before review, the order lockReviewTask states.
	if _, err := tx.Exec(`SELECT 1 FROM tasks WHERE id = $1 FOR UPDATE`, c.Task); err != nil {
		return fmt.Errorf("lock task %s: %w", c.Task, err)
	}
	ts := now.UTC().Truncate(time.Second)
	var id int64
	// A task goes on to other changes. Its last review was of this one when it has
	// a verdict on a pull request that is open, or asks for changes to one.
	err := tx.QueryRow(
		`UPDATE reviews SET state = 'open', closed_at = NULL WHERE id = (
		   SELECT r.id FROM reviews r
		    WHERE r.subject = 'change' AND r.state = 'closed'
		      AND ((r.pr_repo = $2 AND r.pr_number = $3) OR (r.task_id = $1 AND EXISTS (
		             SELECT 1 FROM review_round_heads h
		               JOIN github_pull_requests pr ON pr.repo = h.repo AND pr.number = h.pr_number
		              WHERE h.review_id = r.id AND pr.task_id = $1 AND pr.state = 'open'
		             UNION ALL
		             SELECT 1 FROM review_threads t JOIN github_pull_requests pr ON `+threadOnTaskPull+`
		              WHERE t.review_id = r.id AND t.status = 'open' AND t.intent = 'change_request' AND pr.state = 'open')))
		    ORDER BY r.id DESC LIMIT 1)
		 RETURNING id`, nullText(c.Task), nullText(c.PR.Repo), nullID(c.PR.Number)).Scan(&id)
	switch {
	case err == nil:
		err = RefreshGateReview(tx, id)
	case errors.Is(err, sql.ErrNoRows):
		err = tx.QueryRow(
			`INSERT INTO reviews (task_id, pr_repo, pr_number, subject, state, base_ref, round, opened_by, opened_at)
			 VALUES ($1, $2, $3, 'change', 'open', $4, 0, $5, $6) ON CONFLICT DO NOTHING RETURNING id`,
			nullText(c.Task), nullText(c.PR.Repo), nullID(c.PR.Number), c.newest(), GateActorID, ts).Scan(&id)
	}
	if errors.Is(err, sql.ErrNoRows) || isUniqueViolationOn(err, "reviews_open_task") || isUniqueViolationOn(err, "reviews_open_pr") {
		return fmt.Errorf("%s: %w", c.Subject(), ErrReviewOpen)
	}
	if err != nil {
		return fmt.Errorf("open review of %s: %w", c.Subject(), err)
	}
	return recordReviewEvent(tx, ts, "wl:ReviewOpened", iri.CURIE(iri.Review(id)), GateActorID, eventID, nil)
}

// RefreshGateReview brings a review up to its change: at its newest commit when it
// is behind, threads left open, and with the state its gate says.
func RefreshGateReview(tx *sql.Tx, reviewID int64) error {
	// The second write to the review locks its task, for the foreign key.
	if _, err := lockReviewTask(tx, reviewID); err != nil {
		return err
	}
	if _, err := lockReview(tx, reviewID); err != nil {
		return err
	}
	c, err := openChange(context.Background(), tx, reviewID)
	if err != nil || !c.Gated() || len(c.Pulls) == 0 {
		return err
	}
	if c.behind() {
		if err := advanceReview(tx, reviewID, c.newest()); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE reviews SET state = $2 WHERE id = $1`, reviewID, stateOfGate(c.Gate().State)); err != nil {
		return fmt.Errorf("set state of review %d: %w", reviewID, err)
	}
	return nil
}

// AdoptGateReview moves the review of a pull request to the task the pull request
// turned out to belong to. Where the task has an open review of its own, that one
// goes on, and this one closes once nothing in it holds the change.
func AdoptGateReview(tx *sql.Tx, now time.Time, reviewID int64, eventID int64) error {
	var task string
	err := tx.QueryRow(
		`SELECT t.id FROM reviews r
		   JOIN github_pull_requests pr ON pr.repo = r.pr_repo AND pr.number = r.pr_number
		   JOIN tasks t ON t.id = pr.task_id WHERE r.id = $1 FOR UPDATE OF t`, reviewID).Scan(&task)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read task of review %d: %w", reviewID, err)
	}
	if _, err := lockReview(tx, reviewID); err != nil {
		return err
	}
	var taken, holds bool
	if err := tx.QueryRow(
		`SELECT EXISTS (SELECT 1 FROM reviews WHERE task_id = $1 AND state <> 'closed'),
		        EXISTS (SELECT 1 FROM review_threads WHERE review_id = $2 AND status = 'open' AND intent = 'change_request')`,
		task, reviewID).Scan(&taken, &holds); err != nil {
		return fmt.Errorf("read open review of task %s: %w", task, err)
	}
	switch {
	case taken && holds:
		return nil
	case taken:
		return CloseReview(tx, now, reviewID, "superseded", eventID)
	}
	if _, err := tx.Exec(`UPDATE reviews SET task_id = $2, pr_repo = NULL, pr_number = NULL WHERE id = $1`, reviewID, task); err != nil {
		return fmt.Errorf("move review %d to task %s: %w", reviewID, task, err)
	}
	if _, err := tx.Exec(`UPDATE review_threads SET task_id = $2 WHERE review_id = $1`, reviewID, task); err != nil {
		return fmt.Errorf("move threads of review %d to task %s: %w", reviewID, task, err)
	}
	return nil
}
