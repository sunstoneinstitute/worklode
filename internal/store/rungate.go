// rungate.go joins the review gate (WL-REQ-1777) and the unattended runs
// (WL-SPEC-86): what the gate says of a run's pull request, what a run's rules
// leave to a person at the gate, and which of the two merges.
package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/review"
)

// holdingAttempt finds the open attempt at the pull request aliased pr or at its
// task. An attempt is open until its runner, or the sweep once that is gone, has
// put its work away, also when the run has ended or its lease is lost.
const holdingAttempt = `SELECT ra.run_id, ra.state FROM run_attempts ra
	WHERE ra.ended_at IS NULL AND (ra.task_id = pr.task_id OR (ra.repo = pr.repo AND ra.pr_number = pr.number))
	ORDER BY ra.id DESC LIMIT 1`

// ErrRunHolds is returned for a landing of a pull request whose task an
// unattended run has taken up.
var ErrRunHolds = errors.New("an unattended run holds the task")

// lockPullTasks locks the tasks that pull request number of repo may be about:
// the one it belongs to, and the ones a run worked on when it opened it. A run
// takes a task up under the same lock.
func lockPullTasks(ctx context.Context, tx *sql.Tx, repo string, number int64) error {
	if _, err := tx.ExecContext(ctx,
		`SELECT 1 FROM tasks t WHERE t.id IN (
		   SELECT pr.task_id FROM github_pull_requests pr WHERE pr.repo = $1 AND pr.number = $2
		   UNION SELECT ra.task_id FROM run_attempts ra WHERE ra.repo = $1 AND ra.pr_number = $2)
		  ORDER BY t.id FOR UPDATE`, repo, number); err != nil {
		return fmt.Errorf("lock the task of %s#%d: %w", repo, number, err)
	}
	return nil
}

// ofARun is true for an attempt ra that opened pull request pr. One that has ended
// without a number can have opened the pull request of its branch, when it has pushed
// something or its runner is gone (parkAbandoned).
const ofARun = `ra.repo = pr.repo AND (ra.pr_number = pr.number OR (ra.pr_number = 0 AND ra.task_id = pr.task_id
	AND ra.branch = pr.head_ref AND ra.ended_at IS NOT NULL AND (ra.head_sha <> '' OR ra.needs_person IS NOT NULL)))`

// loadRunReasons fills in what the unattended runs leave to a person of the pull
// requests of each change. Their last word on the commit it is at counts. When they
// have not seen that one, because somebody else pushed it or its runner died before
// it could say so, it is their word on the last commit that they knew. A run that has
// not said anything leaves it to a person. So does one whose repairs a reviewer agent
// has used up, over all runs: they would go on night after night. What people ask for
// on GitHub comes with it.
func loadRunReasons(ctx context.Context, db rowsQueryer, changes []*GateChange) error {
	of := map[prKey]*GateChange{}
	repos, numbers, heads, tasks, branches := []string{}, []int64{}, []string{}, []string{}, []string{}
	for _, c := range changes {
		for _, p := range c.Open {
			if p.HeadSHA != "" {
				of[p.key()] = c
				repos, numbers, heads = append(repos, p.Repo), append(numbers, p.Number), append(heads, p.HeadSHA)
				tasks, branches = append(tasks, p.Task), append(branches, p.branch)
			}
		}
	}
	if len(of) == 0 {
		return nil
	}
	rows, err := db.QueryContext(ctx,
		`SELECT DISTINCT ON (pr.repo, pr.number) pr.repo, pr.number, a.run_id, a.max_repairs, a.needs_person IS NOT NULL, coalesce(a.needs_person, '{}')::text
		   FROM unnest($1::text[], $2::bigint[], $3::text[], $4::text[], $5::text[]) AS pr(repo, number, head, task_id, head_ref)
		   JOIN LATERAL (
		     SELECT ra.*, ru.max_repairs, first_value(ra.head_sha) OVER (ORDER BY ra.id DESC) AS newest
		       FROM run_attempts ra JOIN runs ru ON ru.id = ra.run_id WHERE `+ofARun+`
		   ) a ON true
		  ORDER BY pr.repo, pr.number, a.head_sha = pr.head DESC, a.head_sha = a.newest DESC, a.needs_person IS NOT NULL DESC, a.id DESC`, repos, numbers, heads, tasks, branches)
	if err != nil {
		return fmt.Errorf("read what runs leave to a person: %w", err)
	}
	repos, numbers = []string{}, []int64{}
	if _, err = collectRows(rows, "read what runs leave to a person", func(r rowScanner) (struct{}, error) {
		var k prKey
		var run int64
		var repairs int
		var judged bool
		var said string
		if err := r.Scan(&k.repo, &k.number, &run, &repairs, &judged, &said); err != nil {
			return struct{}{}, err
		}
		why, err := scanTextArray(said)
		c := of[k]
		repos, numbers = append(repos, k.repo), append(numbers, k.number)
		if !judged {
			c.Left = append(c.Left, fmt.Sprintf("unattended run %d has not said whether its rules leave it to a person", run))
		}
		for _, w := range why {
			c.Left = append(c.Left, fmt.Sprintf("unattended run %d says: %s", run, w))
		}
		if by, times := c.Row(); times > repairs {
			c.Left = append(c.Left, fmt.Sprintf("%s asked for changes %d times in a row", by, times))
		}
		return struct{}{}, err
	}); err != nil {
		return err
	}
	rows, err = db.QueryContext(ctx, askingOnGitHub, repos, numbers)
	if err != nil {
		return fmt.Errorf("read requests on GitHub: %w", err)
	}
	_, err = collectRows(rows, "read requests on GitHub", func(r rowScanner) (struct{}, error) {
		var q review.GitHubRequest
		err := r.Scan(&q.Repo, &q.Number, &q.By, &q.At)
		c := of[prKey{q.Repo, q.Number}]
		c.OnGitHub = append(c.OnGitHub, q)
		return struct{}{}, err
	})
	return err
}

// askingOnGitHub reads the people whose last review on GitHub asks for changes to one
// of the pull requests $1 and $2 (WL-REQ-1777). Apps and the accounts of agents do not
// count, nor do people who may not write to the repository. While nobody knows that of
// somebody they count: the search for lost deliveries asks GitHub. The run itself is
// never one of them, because GitHub lets no author request changes.
const askingOnGitHub = `SELECT repo, pr_number, reviewer, submitted_at FROM (
	SELECT DISTINCT ON (rv.repo, rv.pr_number, rv.reviewer) rv.* FROM github_reviews rv
	 WHERE (rv.repo, rv.pr_number) IN (SELECT * FROM unnest($1::text[], $2::bigint[])) AND rv.state <> 'commented'
	 ORDER BY rv.repo, rv.pr_number, rv.reviewer, rv.submitted_at DESC) last
	WHERE state = 'changes_requested' AND coalesce(writer, true)
	  AND NOT EXISTS (SELECT 1 FROM actors a WHERE lower(a.github_username) = lower(reviewer) AND a.kind <> 'human')
	ORDER BY submitted_at, reviewer`

// RunPullNumbers lists the open pull requests of repo that a run opened.
func (s *Store) RunPullNumbers(ctx context.Context, repo string) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT pr.number FROM github_pull_requests pr WHERE pr.repo = $1 AND pr.state = 'open'
		    AND EXISTS (SELECT 1 FROM run_attempts ra WHERE `+ofARun+`) ORDER BY pr.number`, repo)
	if err != nil {
		return nil, fmt.Errorf("list the runs' pull requests of %s: %w", repo, err)
	}
	return collectRows(rows, "list the runs' pull requests of "+repo, func(r rowScanner) (n int64, err error) { return n, r.Scan(&n) })
}

// UnknownReviewers lists who asks for changes to a pull request number of repo, and
// may or may not write there.
func (s *Store) UnknownReviewers(ctx context.Context, repo string, number int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT reviewer FROM github_reviews
		  WHERE repo = $1 AND pr_number = $2 AND state = 'changes_requested' AND writer IS NULL ORDER BY reviewer`, repo, number)
	if err != nil {
		return nil, fmt.Errorf("list unknown reviewers of %s#%d: %w", repo, number, err)
	}
	return collectRows(rows, "list unknown reviewers", scanString)
}

// SetReviewer stores whether reviewer may write to repo, for the reviews that nobody
// knew it of.
func (s *Store) SetReviewer(ctx context.Context, repo, reviewer string, writer bool) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE github_reviews SET writer = $3 WHERE repo = $1 AND reviewer = $2 AND writer IS NULL`, repo, reviewer, writer); err != nil {
		return fmt.Errorf("store whether %s may write to %s: %w", reviewer, repo, err)
	}
	return nil
}

// runReasons are the reasons of a run as they are stored: one line each, and no
// more and no longer than an agent's. They are cut and not refused, because the
// runner sends them as it hands the change over.
func runReasons(in []string) []string {
	out := []string{}
	for _, r := range in {
		r = strings.Join(strings.Fields(strings.ToValidUTF8(strings.ReplaceAll(r, "\x00", ""), "")), " ")
		if len(r) > maxNeedsPersonLength {
			cut := maxNeedsPersonLength - len("…")
			for !utf8.RuneStart(r[cut]) {
				cut--
			}
			r = r[:cut] + "…"
		}
		if r != "" && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out[:min(len(out), maxNeedsPerson)]
}

// gateModes returns the review_gate of the projects of repos, without those that
// have it off.
func gateModes(ctx context.Context, db rowsQueryer, repos []string) (map[string]string, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT m.repo, p.settings->>'review_gate' FROM project_repos m JOIN projects p ON p.id = m.project_id
		  WHERE m.repo = ANY($1) AND coalesce(p.settings->>'review_gate', 'off') <> 'off'`, repos)
	if err != nil {
		return nil, fmt.Errorf("read review gates: %w", err)
	}
	out := map[string]string{}
	_, err = collectRows(rows, "read review gates", func(r rowScanner) (struct{}, error) {
		var repo, mode string
		err := r.Scan(&repo, &mode)
		out[repo] = mode
		return struct{}{}, err
	})
	return out, err
}

// runPull is a pull request of a run, and the task it is for. Number 0 is one that
// is not open yet.
type runPull struct {
	prKey
	task string
}

// runGates returns what the gate says of pull requests of runs. A pull request
// whose project has no gate is left out.
func (s *Store) runGates(ctx context.Context, pulls []runPull) (map[runPull]*model.RunGate, error) {
	out := map[runPull]*model.RunGate{}
	if len(pulls) == 0 {
		return out, nil
	}
	repos := make([]string, len(pulls))
	for i, k := range pulls {
		repos[i] = k.repo
	}
	modes, err := gateModes(ctx, s.db, repos)
	if err != nil || len(modes) == 0 {
		return out, err
	}
	var keys, tasks []string
	for _, k := range pulls {
		mode := modes[k.repo]
		if mode == "" {
			continue
		}
		tasks = append(tasks, k.task)
		g := &model.RunGate{ReviewGate: model.ReviewGate{Mode: mode, State: "missing", Summary: "No pull request yet"}}
		if k.number > 0 {
			g.Summary = fmt.Sprintf("Worklode knows of no open pull request #%d", k.number)
			keys = append(keys, k.prKey.String())
		}
		out[k] = g
	}
	return out, s.snapshot(ctx, func(db rowsQueryer) error {
		open, err := gatePulls(ctx, db, `pr.repo || '#' || pr.number = ANY($1) OR pr.task_id IN (
			SELECT x.task_id FROM github_pull_requests x WHERE x.repo || '#' || x.number = ANY($1))`, keys)
		if err != nil {
			return err
		}
		changes, _, err := changesOf(ctx, db, open)
		if err != nil {
			return err
		}
		of := map[prKey]*model.RunGate{}
		for _, c := range changes {
			for _, p := range c.Open {
				of[p.key()] = c.runGate(p)
			}
		}
		answered, err := agentsStarted(ctx, db, tasks)
		if err != nil {
			return err
		}
		for k, g := range out {
			if known := of[k.prKey]; known != nil {
				g = new(*known)
				out[k] = g
			}
			g.AnsweredAt = answered[k.task]
		}
		return nil
	})
}

// mergedAnyway returns the gate, as it was, of the pull requests that merged although
// somebody asked for changes to that commit, or to any on GitHub. Review is 0 for the
// latter alone. Their review is closed by now.
func mergedAnyway(ctx context.Context, db rowsQueryer, pulls []string) (map[prKey]*model.RunGate, error) {
	merged, err := pullsIn(ctx, db, "merged", `pr.repo || '#' || pr.number = ANY($1)`, pulls)
	if err != nil || len(merged) == 0 {
		return nil, err
	}
	var changes []*GateChange
	for _, p := range merged {
		c := &GateChange{Task: p.Task, PR: model.ReviewHead{Repo: p.Repo, Number: p.Number}}
		if c.setPulls([]GatePull{p}); !c.Gated() {
			continue
		}
		c.Review, err = scanReviewRow(db.QueryRowContext(ctx, `SELECT `+reviewColumns+` FROM reviews r
			  WHERE r.subject = 'change' AND (r.task_id = $1 OR (r.pr_repo = $2 AND r.pr_number = $3))
			  ORDER BY r.id DESC LIMIT 1`, p.Task, p.Repo, p.Number))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read the last review of %s: %w", c.Subject(), err)
		}
		changes = append(changes, c)
	}
	if err := loadVerdicts(ctx, db, changes); err != nil {
		return nil, err
	}
	out := map[prKey]*model.RunGate{}
	for _, c := range changes {
		g, who := c.runGate(c.Open[0]), c.AskedOnGitHub()
		if g.State != "rejected" && len(who) > 0 {
			g.State, g.Summary, g.Review = "rejected", strings.Join(who, ", ")+" asked for changes on GitHub", 0
		}
		if g.State == "rejected" {
			out[c.Open[0].key()] = g
		}
	}
	return out, nil
}

// agentsStarted returns when the newest agent of any run on each task was started.
// It got the requests for changes that were there: the runner reads them once it
// has reported the start. One that was cut short by money, a stop or an outage
// answered nothing, and the next run goes on where it was.
func agentsStarted(ctx context.Context, db rowsQueryer, tasks []string) (map[string]*time.Time, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT a.task_id, max(g.started_at) FROM run_attempts a JOIN run_agents g ON g.attempt_id = a.id
		  WHERE a.task_id = ANY($1)
		    AND NOT (coalesce(a.park_reason, '') IN (`+nextRunGoesOn+`) AND coalesce(g.outcome, '') <> 'done')
		  GROUP BY a.task_id`, tasks)
	if err != nil {
		return nil, fmt.Errorf("read the newest agents: %w", err)
	}
	out := map[string]*time.Time{}
	_, err = collectRows(rows, "read the newest agents", func(r rowScanner) (struct{}, error) {
		var task string
		var at time.Time
		err := r.Scan(&task, &at)
		out[task] = new(at.UTC())
		return struct{}{}, err
	})
	return out, err
}

// runGate is the gate of the change as the run that opened p reads it.
func (c *GateChange) runGate(p GatePull) *model.RunGate {
	g := &model.RunGate{ReviewGate: c.Gate(), HeadSHA: p.HeadSHA}
	g.Mode = p.Mode
	if c.Review != nil {
		g.Review = c.Review.ID
	}
	if g.State != "rejected" {
		return g
	}
	asks := slices.Clone(c.threads)
	for _, v := range c.Rejections() {
		asks = append(asks, model.GateRequest{By: v.Actor, Person: v.Person, At: v.At, Review: v.Review})
	}
	// One entry for each asker and review, at the last they said there.
	slices.SortFunc(asks, func(a, b model.GateRequest) int { return b.At.Compare(a.At) })
	for _, a := range asks {
		if i := slices.IndexFunc(g.Asked, func(b model.GateRequest) bool { return a.By == b.By && a.Review == b.Review }); i >= 0 {
			g.Asked[i].Person = g.Asked[i].Person || a.Person
			continue
		}
		a.At = a.At.UTC()
		g.Asked = append(g.Asked, a)
	}
	slices.SortFunc(g.Asked, func(a, b model.GateRequest) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Review, b.Review), strings.Compare(a.By, b.By))
	})
	return g
}

// countRequestsFromGate has requests for changes count from RunGate.AnsweredAt where
// that is before Since and the project has a gate: an attempt that began without an
// agent has answered none.
func countRequestsFromGate(ctx context.Context, tx *sql.Tx, open []model.RunPullRequest) error {
	repos, tasks := make([]string, len(open)), make([]string, len(open))
	for i, p := range open {
		repos[i], tasks[i] = p.Repo, p.Task
	}
	modes, err := gateModes(ctx, tx, repos)
	if err != nil || len(modes) == 0 {
		return err
	}
	answered, err := agentsStarted(ctx, tx, tasks)
	if err != nil {
		return err
	}
	for i, p := range open {
		if at := answered[p.Task]; at != nil && modes[p.Repo] != "" && at.Before(p.Since) {
			open[i].Since = *at
		}
	}
	return nil
}

// withGates sets Gate on attempts.
func (s *Store) withGates(ctx context.Context, attempts ...*model.RunAttempt) error {
	keys := make([]runPull, len(attempts))
	for i, a := range attempts {
		keys[i] = runPull{prKey{a.Repo, a.PRNumber}, a.Task}
	}
	gates, err := s.runGates(ctx, keys)
	if err != nil {
		return err
	}
	for i, a := range attempts {
		a.Gate = gates[keys[i]]
	}
	return nil
}

// gateLetsMerge refuses leave to merge attempt a unless the review gate, where its
// project enforces one, calls the attempt's commit approved. It locks the task
// first, as a verdict does, so that the two do not cross.
func (s *Store) gateLetsMerge(ctx context.Context, tx *sql.Tx, a *runAttempt) error {
	modes, err := gateModes(ctx, tx, []string{a.Repo})
	if err != nil || modes[a.Repo] != review.GateEnforce {
		return err
	}
	if err := lockPullTasks(ctx, tx, a.Repo, a.PRNumber); err != nil {
		return err
	}
	c, p, err := changeOfPull(ctx, tx, a.Repo, a.PRNumber)
	if err != nil {
		return err
	}
	state, why := "unknown", "Worklode knows of no open pull request with that number"
	switch {
	case c == nil:
		var merged bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM github_pull_requests
			WHERE repo = $1 AND number = $2 AND state = 'merged')`, a.Repo, a.PRNumber).Scan(&merged); err != nil {
			return fmt.Errorf("read %s#%d: %w", a.Repo, a.PRNumber, err)
		}
		if merged {
			return nil // there is nothing left to let through
		}
	case p.HeadSHA != a.HeadSHA:
		why = fmt.Sprintf("Worklode knows it at %s, and the run at %s", cmp.Or(p.HeadSHA, "no commit"), cmp.Or(a.HeadSHA, "no commit"))
	default:
		g := c.Gate()
		if g.State == "approved" {
			return nil
		}
		state, why = g.State, g.Summary
	}
	s.metrics.runGateRefused(state)
	return fmt.Errorf("the review gate does not let #%d merge: %s: %w", a.PRNumber, why, ErrRunConflict)
}

// landingAsked reports whether Worklode is asking GitHub at this moment to land a
// pull request of the task, or one that a run opened for it. The task is locked
// (lockPullTasks). A run that took it up now would hold a change that merges under
// it. An answer that was lost holds the task no longer than the landing itself.
func landingAsked(ctx context.Context, tx *sql.Tx, now time.Time, taskID string) (asked bool, err error) {
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM github_pull_requests pr
		   JOIN review_landings l ON l.repo = pr.repo AND l.pr_number = pr.number AND l.head_sha = pr.head_sha
		  WHERE pr.state = 'open' AND l.outcome = 'requested' AND l.next_try_at > $2
		    AND (pr.task_id = $1 OR EXISTS (SELECT 1 FROM run_attempts ra
		                                     WHERE ra.task_id = $1 AND ra.repo = pr.repo AND ra.pr_number = pr.number)))`,
		taskID, now.UTC()).Scan(&asked); err != nil {
		return false, fmt.Errorf("look for a landing of task %s: %w", taskID, err)
	}
	return asked, nil
}
