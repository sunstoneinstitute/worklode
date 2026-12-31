// reviewgateloop.go answers what the review gate asks of GitHub (WL-REQ-1777): the
// status each commit should have, the pull requests to land and the landings to
// take back. All of it is computed from the stored facts on every read, and the
// rows here only say what Worklode did last.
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

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/review"
)

// snapshot runs read on one state of the database, so that pull requests, verdicts
// and threads read one after the other belong together.
func (s *Store) snapshot(ctx context.Context, read func(db rowsQueryer) error) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return fmt.Errorf("begin snapshot: %w", err)
	}
	defer tx.Rollback()
	return read(tx)
}

// LockReviewGate lets one server at a time run the review gate loop, as
// LockMergeStatuses does for the merge status.
func (s *Store) LockReviewGate(ctx context.Context) (unlock func(), ok bool, err error) {
	return s.tryLock(ctx, "worklode-review-gate")
}

// GateStatus is the review status one commit should have.
type GateStatus struct {
	Repo, SHA          string
	State, Description string
	// Shown is the state last posted, "" when nothing was or nobody knows, and
	// ShownDescription what it said.
	Shown, ShownDescription string
	// Stands are the pull requests a success under enforce rests on, at the
	// heads that were approved. GitHub is asked whether they still are, because
	// a delivery can be late or lost.
	Stands []model.ReviewHead
	// On is the commit a merge queue entry starts from when nothing stored says
	// what it is. A success holds only when GitHub has it on a base branch.
	On string
}

// commitKey is one commit of one repository.
type commitKey struct{ repo, sha string }

// queueEntry is one stored merge queue entry with what is known of its pull
// request.
type queueEntry struct {
	commitKey
	base      string
	number    int64
	prHead    string
	live      bool
	landed    bool // the entry is on the default branch
	onLanded  bool // its base is
	pullState string
}

// gateFacts is one reading of every gated change.
type gateFacts struct {
	changes []*GateChange
	pulls   map[prKey]GatePull
	of      map[prKey]*GateChange
}

func readGateFacts(ctx context.Context, db rowsQueryer) (*gateFacts, error) {
	pulls, err := gatePulls(ctx, db, gatedChanges)
	if err != nil {
		return nil, err
	}
	changes, _, err := changesOf(ctx, db, pulls)
	if err != nil {
		return nil, err
	}
	f := &gateFacts{changes: changes, pulls: map[prKey]GatePull{}, of: map[prKey]*GateChange{}}
	for _, c := range changes {
		for _, p := range c.Open {
			f.pulls[p.key()], f.of[p.key()] = p, c
		}
	}
	return f, nil
}

// approved reports whether the pull request k is at head and base in a change that
// enforce lets merge.
func (f *gateFacts) approved(k prKey, head, base string) bool {
	p, ok := f.pulls[k]
	return ok && p.Mode == review.GateEnforce && !p.Draft && p.HeadSHA == head && p.BaseRef == base &&
		f.of[k].Gate().State == "approved"
}

// DueGateStatuses returns the review statuses that differ from the last one
// posted, those that hold a merge first (WL-REQ-1777). In a repository with the
// gate on, each head of an open pull request and each live merge queue entry has
// one. counts is how many open changes the gate has in each state.
func (s *Store) DueGateStatuses(ctx context.Context) (due []GateStatus, counts map[string]int, err error) {
	err = s.snapshot(ctx, func(db rowsQueryer) error {
		due, counts, err = dueGateStatuses(ctx, db)
		return err
	})
	return due, counts, err
}

func dueGateStatuses(ctx context.Context, db rowsQueryer) ([]GateStatus, map[string]int, error) {
	facts, err := readGateFacts(ctx, db)
	if err != nil {
		return nil, nil, err
	}
	counts := map[string]int{}
	want := map[commitKey]GateStatus{}
	// One commit can be the head of several pull requests, and GitHub shows one
	// status for all of them: the worst.
	add := func(st GateStatus) {
		k := commitKey{st.Repo, st.SHA}
		if old, ok := want[k]; ok {
			if !review.WorseStatus(st.State, old.State) {
				st, old = old, st
			}
			st.Stands = append(st.Stands, old.Stands...)
			st.On = cmp.Or(st.On, old.On)
		}
		want[k] = st
	}
	for _, c := range facts.changes {
		g := c.Gate()
		counts[g.State]++
		for _, p := range c.Open {
			if p.Mode == review.GateOff || p.HeadSHA == "" {
				continue
			}
			st := GateStatus{Repo: p.Repo, SHA: p.HeadSHA}
			st.State, st.Description = review.Status(p.Mode, g, p.Draft)
			if p.Mode == review.GateEnforce && st.State == "success" {
				st.Stands = c.Pulls
			}
			add(st)
		}
	}
	entries, modes, err := queueEntries(ctx, db)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		if e.live {
			add(facts.entryStatus(e, entries, modes[e.repo]))
		}
	}
	due, err := dropShown(ctx, db, want)
	if err != nil {
		return nil, nil, err
	}
	released, err := releasedStatuses(ctx, db)
	return append(due, released...), counts, err
}

// queueEntries reads every stored merge queue entry of the gated repositories and
// each repository's mode.
func queueEntries(ctx context.Context, db rowsQueryer) (map[commitKey]queueEntry, map[string]string, error) {
	modes := map[string]string{}
	rows, err := db.QueryContext(ctx,
		`SELECT g.repo, g.head_sha, g.base_sha, g.pr_number, coalesce(g.pr_head_sha, ''), g.ended_at IS NULL,
		        EXISTS (SELECT 1 FROM main_commits mc WHERE mc.repo = g.repo AND mc.sha = g.head_sha),
		        EXISTS (SELECT 1 FROM main_commits mc WHERE mc.repo = g.repo AND mc.sha = g.base_sha),
		        coalesce(pr.state, ''), p.settings->>'review_gate'
		   FROM github_merge_groups g
		   JOIN project_repos m ON m.repo = g.repo JOIN projects p ON p.id = m.project_id
		   LEFT JOIN github_pull_requests pr ON pr.repo = g.repo AND pr.number = g.pr_number
		  WHERE coalesce(p.settings->>'review_gate', 'off') <> 'off'`)
	if err != nil {
		return nil, nil, fmt.Errorf("read merge queue entries: %w", err)
	}
	list, err := collectRows(rows, "read merge queue entries", func(r rowScanner) (queueEntry, error) {
		var e queueEntry
		var mode string
		err := r.Scan(&e.repo, &e.sha, &e.base, &e.number, &e.prHead, &e.live, &e.landed, &e.onLanded, &e.pullState, &mode)
		modes[e.repo] = mode
		return e, err
	})
	if err != nil {
		return nil, nil, err
	}
	out := map[commitKey]queueEntry{}
	for _, e := range list {
		out[e.commitKey] = e
	}
	return out, modes, nil
}

// entryStatus is the status of a live merge queue entry. Merging it merges every
// entry it is built on that has not landed, so under enforce it needs all of
// their pull requests approved, each at the head its entry was built from.
func (f *gateFacts) entryStatus(e queueEntry, entries map[commitKey]queueEntry, mode string) GateStatus {
	out := GateStatus{Repo: e.repo, SHA: e.sha}
	if mode != review.GateEnforce {
		out.State, out.Description = "success", "Advisory: the queue entry's pull request is not known"
		if c := f.of[prKey{e.repo, e.number}]; c != nil {
			out.State, out.Description = review.Status(mode, c.Gate(), false)
		}
		return out
	}
	for at, n := e, 0; ; n++ {
		if n == maxQueueAhead {
			out.State, out.Description, out.Stands = "pending", "Too many entries ahead in the merge queue", nil
			return out
		}
		state, why, stands := f.linkStatus(at)
		if at.sha != e.sha {
			why = "Behind a pull request that may not merge. " + why
		}
		if n == 0 || review.WorseStatus(state, out.State) {
			out.State, out.Description = state, why
		}
		out.Stands = append(out.Stands, stands...)
		if at.onLanded {
			return out
		}
		next, ok := entries[commitKey{at.repo, at.base}]
		if !ok {
			out.On = at.base
			return out
		}
		if next.landed {
			return out
		}
		at = next
	}
}

// linkStatus judges the pull request of one entry by itself.
func (f *gateFacts) linkStatus(e queueEntry) (state, why string, stands []model.ReviewHead) {
	k := prKey{e.repo, e.number}
	name := k.String()
	c, open := f.of[k]
	switch {
	case e.pullState == "merged":
		return "success", name + " has merged", nil
	case !open && e.pullState == "":
		// The search for lost deliveries brings it.
		return "pending", name + " is not known to Worklode yet", nil
	case !open:
		return "failure", name + " is closed", nil
	case e.prHead == "":
		return "failure", name + " was queued at a commit Worklode does not know", nil
	case e.prHead != f.pulls[k].HeadSHA:
		return "failure", name + " has other commits than the ones queued", nil
	}
	state, why = review.Status(review.GateEnforce, c.Gate(), f.pulls[k].Draft)
	if state == "success" {
		stands = c.Pulls
	}
	return state, name + ": " + why, stands
}

// dropShown removes from want what GitHub shows already and puts the rest in the
// order to post it.
func dropShown(ctx context.Context, db rowsQueryer, want map[commitKey]GateStatus) ([]GateStatus, error) {
	repos, shas := []string{}, []string{}
	for k := range want {
		repos, shas = append(repos, k.repo), append(shas, k.sha)
	}
	rows, err := db.QueryContext(ctx,
		`SELECT s.repo, s.sha, s.state, s.description FROM review_statuses s
		   JOIN unnest($1::text[], $2::text[]) AS w(repo, sha) ON w.repo = s.repo AND w.sha = s.sha`, repos, shas)
	if err != nil {
		return nil, fmt.Errorf("read review statuses: %w", err)
	}
	shown, err := collectRows(rows, "read review statuses", scanShownStatus)
	if err != nil {
		return nil, err
	}
	for _, h := range shown {
		k := commitKey{h.Repo, h.SHA}
		w := want[k]
		w.Shown, w.ShownDescription = h.Shown, h.ShownDescription
		want[k] = w
	}
	out := []GateStatus{}
	for _, w := range want {
		w.Description = review.StatusDescription(w.Description)
		if w.Shown != w.State || w.ShownDescription != w.Description {
			out = append(out, w)
		}
	}
	slices.SortFunc(out, func(a, b GateStatus) int {
		switch {
		case review.WorseStatus(a.State, b.State):
			return -1
		case review.WorseStatus(b.State, a.State):
			return 1
		}
		return cmp.Or(strings.Compare(a.Repo, b.Repo), strings.Compare(a.SHA, b.SHA))
	})
	return out, nil
}

func scanShownStatus(r rowScanner) (GateStatus, error) {
	var g GateStatus
	return g, r.Scan(&g.Repo, &g.SHA, &g.Shown, &g.ShownDescription)
}

// releasedStatuses are the successes that let go of commits held from before a
// repository's gate was turned off: a repository can still require the status.
func releasedStatuses(ctx context.Context, db rowsQueryer) ([]GateStatus, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT s.repo, s.sha, s.state, s.description FROM review_statuses s
		  WHERE s.state <> 'success'
		    AND NOT EXISTS (SELECT 1 FROM project_repos m JOIN projects p ON p.id = m.project_id
		                     WHERE m.repo = s.repo AND coalesce(p.settings->>'review_gate', 'off') <> 'off')
		    AND `+liveCommit+` ORDER BY s.repo, s.sha`)
	if err != nil {
		return nil, fmt.Errorf("read held commits: %w", err)
	}
	out, err := collectRows(rows, "read held commits", scanShownStatus)
	for i := range out {
		out[i].State, out[i].Description = "success", "Review not required"
	}
	return out, err
}

// liveCommit is true for a review_statuses row s that GitHub may merge on.
const liveCommit = `(EXISTS (SELECT 1 FROM github_pull_requests pr WHERE pr.repo = s.repo AND pr.head_sha = s.sha AND pr.state = 'open')
	OR EXISTS (SELECT 1 FROM github_merge_groups g WHERE g.repo = s.repo AND g.head_sha = s.sha AND g.ended_at IS NULL))`

// ForgetGateStatus marks what GitHub shows on a commit as unknown, before a post
// whose answer can be lost. The row stays, so that a commit that may be held is
// still released when the gate is turned off.
func (s *Store) ForgetGateStatus(ctx context.Context, g GateStatus) error {
	return s.writeGateStatus(ctx, g.Repo, g.SHA, "", "")
}

// RecordGateStatus stores the status posted on a commit. It forgets a success on a
// commit nothing can merge any more. A status that holds one stays, for a pull
// request that opens again after the gate is off.
func (s *Store) RecordGateStatus(ctx context.Context, g GateStatus) error {
	if err := s.writeGateStatus(ctx, g.Repo, g.SHA, g.State, g.Description); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM review_statuses s WHERE s.state = 'success' AND NOT `+liveCommit); err != nil {
		return fmt.Errorf("prune review statuses: %w", err)
	}
	return nil
}

func (s *Store) writeGateStatus(ctx context.Context, repo, sha, state, description string) error {
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO review_statuses (repo, sha, state, description, posted_at) VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (repo, sha) DO UPDATE SET
		   state = excluded.state, description = excluded.description, posted_at = excluded.posted_at`,
		repo, sha, state, description, s.Now().UTC()); err != nil {
		return fmt.Errorf("record review status %s@%s: %w", repo, sha, err)
	}
	return nil
}

// GateLanding is one approved pull request to land, or a landing to take back.
type GateLanding struct {
	Repo, HeadSHA, BaseRef string
	Number                 int64
	Task                   string
	// Op is what was asked of GitHub last, and Failures how many tries in a row
	// did not work.
	Op       string
	Failures int
	// Unsure is that GitHub may have done Op although Worklode never heard so.
	Unsure bool
}

func (l GateLanding) key() prKey { return prKey{l.Repo, l.Number} }

// landingUnknownFor is how long a landing whose answer was lost waits before it
// is asked for again.
const landingUnknownFor = 5 * time.Minute

// DueGateLandings returns the approved pull requests nobody landed yet, and the
// landings Worklode asked for whose approval is gone. land holds only pull
// requests whose review status is a success on GitHub, that no deploy order holds,
// that are not in a merge queue, and whose task no unattended run holds: the run
// merges it, or hands it over. While an agent of the run works on one, a landing
// from before is taken back too. At any other time the run may have put it in the
// queue itself.
func (s *Store) DueGateLandings(ctx context.Context) (land, undo []GateLanding, err error) {
	err = s.snapshot(ctx, func(db rowsQueryer) error {
		facts, err := readGateFacts(ctx, db)
		if err != nil {
			return err
		}
		approved := func(l GateLanding) bool { return facts.approved(l.key(), l.HeadSHA, l.BaseRef) }
		rows, err := db.QueryContext(ctx,
			`SELECT pr.repo, pr.head_sha, coalesce(pr.base_ref, ''), pr.number, coalesce(pr.task_id, ''), coalesce(l.op, 'merge'),
			        CASE WHEN l.outcome = 'cancelled' OR l.base_ref <> pr.base_ref THEN 0 ELSE coalesce(l.attempts, 0) END,
			        coalesce(l.op <> 'merge' AND l.outcome IN ('requested', 'error'), false)
			   FROM github_pull_requests pr
			   JOIN review_statuses rs ON rs.repo = pr.repo AND rs.sha = pr.head_sha AND rs.state = 'success'
			   JOIN merge_statuses ms ON ms.repo = pr.repo AND ms.sha = pr.head_sha AND ms.waits_for = ''
			   LEFT JOIN tasks t ON t.id = pr.task_id
			   LEFT JOIN review_landings l ON l.repo = pr.repo AND l.pr_number = pr.number AND l.head_sha = pr.head_sha
			  WHERE pr.state = 'open' AND pr.queued_at IS NULL AND coalesce(t.state, '') <> 'abandoned'
			    AND (l.outcome IS NULL OR l.outcome = 'cancelled' OR l.base_ref <> pr.base_ref OR l.next_try_at <= $1)
			  ORDER BY pr.repo, pr.number`, s.Now().UTC())
		if err != nil {
			return fmt.Errorf("read pull requests to land: %w", err)
		}
		if land, err = collectRows(rows, "read pull requests to land", scanGateLanding); err != nil {
			return err
		}
		land = slices.DeleteFunc(land, func(l GateLanding) bool { return !approved(l) || facts.pulls[l.key()].heldBy != 0 })
		rows, err = db.QueryContext(ctx,
			`SELECT l.repo, l.head_sha, l.base_ref, l.pr_number, coalesce(pr.task_id, ''), l.op, l.attempts, l.outcome <> 'ok'
			   FROM review_landings l JOIN github_pull_requests pr ON pr.repo = l.repo AND pr.number = l.pr_number
			  WHERE pr.state = 'open' AND l.op <> 'merge' AND l.outcome IN ('requested', 'ok', 'error')
			  ORDER BY l.repo, l.pr_number, l.requested_at`)
		if err != nil {
			return fmt.Errorf("read landings: %w", err)
		}
		undo, err = collectRows(rows, "read landings", scanGateLanding)
		undo = slices.DeleteFunc(undo, func(l GateLanding) bool { return approved(l) && !facts.pulls[l.key()].atWork })
		return err
	})
	return land, undo, err
}

func scanGateLanding(r rowScanner) (GateLanding, error) {
	var l GateLanding
	return l, r.Scan(&l.Repo, &l.HeadSHA, &l.BaseRef, &l.Number, &l.Task, &l.Op, &l.Failures, &l.Unsure)
}

// ErrNotApproved is returned when a landing's approval is gone.
var ErrNotApproved = errors.New("the change is not approved at this head")

// RequestLanding records that Worklode is about to ask GitHub for l by op, unless
// the change is no longer approved at that head and base (ErrNotApproved) or an
// unattended run has taken its task up (ErrRunHolds). It is the last look before
// the call. From here until the answer no run takes the task up (landingAsked).
func RequestLanding(tx *sql.Tx, now time.Time, l GateLanding, op string) error {
	ctx := context.Background()
	if err := lockPullTasks(ctx, tx, l.Repo, l.Number); err != nil {
		return err
	}
	c, p, err := changeOfPull(ctx, tx, l.Repo, l.Number)
	if err != nil {
		return err
	}
	if c == nil || p.Mode != review.GateEnforce || p.Draft || p.HeadSHA != l.HeadSHA || p.BaseRef != l.BaseRef ||
		c.Gate().State != "approved" {
		return fmt.Errorf("%s: %w", l.key(), ErrNotApproved)
	}
	if p.heldBy != 0 {
		return fmt.Errorf("%s: run %d: %w", l.key(), p.heldBy, ErrRunHolds)
	}
	next := now.Add(landingUnknownFor)
	return writeLanding(tx, now, l, op, "requested", "", &next)
}

// SettleLanding stores how a landing went: outcome is ok, refused, error or
// cancelled. next is when to try again, nil for never.
func (s *Store) SettleLanding(ctx context.Context, l GateLanding, op, outcome, message string, next *time.Time) error {
	return s.Tx(ctx, func(tx *sql.Tx) error { return writeLanding(tx, s.Now(), l, op, outcome, message, next) })
}

func writeLanding(tx *sql.Tx, now time.Time, l GateLanding, op, outcome, message string, next *time.Time) error {
	var at sql.NullTime
	if next != nil {
		at = sql.NullTime{Time: next.UTC(), Valid: true}
	}
	if _, err := tx.Exec(
		`INSERT INTO review_landings (repo, pr_number, head_sha, base_ref, op, outcome, message, attempts, requested_at, next_try_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		 ON CONFLICT (repo, pr_number, head_sha) DO UPDATE SET
		   dropped = CASE WHEN excluded.outcome = 'ok' THEN review_landings.dropped ELSE '' END,
		   base_ref = excluded.base_ref, op = excluded.op, outcome = excluded.outcome, message = excluded.message,
		   attempts = excluded.attempts, requested_at = excluded.requested_at, next_try_at = excluded.next_try_at`,
		l.Repo, l.Number, l.HeadSHA, l.BaseRef, op, outcome, message, l.Failures+1, now.UTC(), at); err != nil {
		return fmt.Errorf("record landing of %s: %w", l.key(), err)
	}
	return nil
}

// DropLanding stores that GitHub stopped landing pull request number of repo at head
// sha and why, or with no reason that it goes on. It changes nothing unless Worklode
// asked for the landing. LandingDropUnknown does not replace a reason: the sync says
// it of a drop whose delivery can be stored just before.
func DropLanding(tx *sql.Tx, repo string, number int64, sha, reason string) error {
	if _, err := tx.Exec(
		`UPDATE review_landings SET dropped = $4
		  WHERE repo = $1 AND pr_number = $2 AND head_sha = $3 AND op <> 'merge' AND outcome IN ('requested', 'ok')
		    AND (dropped = '' OR $4 <> $5)`,
		repo, number, sha, reason, LandingDropUnknown); err != nil {
		return fmt.Errorf("record landing of %s#%d as dropped: %w", repo, number, err)
	}
	return nil
}

// AskedLanding is what Worklode believes GitHub does to land a pull request.
type AskedLanding struct {
	Op      string // auto_merge or enqueue, or "" when Worklode asked for neither
	Dropped string // why GitHub stopped, or ""
	Queued  bool   // in the merge queue, whoever put it there
}

// LandingAsked returns what Worklode knew at before about the landing of pull request
// number of repo at head sha.
func (s *Store) LandingAsked(ctx context.Context, repo string, number int64, sha string, before time.Time) (AskedLanding, error) {
	var l AskedLanding
	err := s.db.QueryRowContext(ctx,
		`SELECT coalesce(l.op, ''), coalesce(l.dropped, ''), coalesce(pr.queued_at < $4, false)
		   FROM github_pull_requests pr
		   LEFT JOIN review_landings l ON l.repo = pr.repo AND l.pr_number = pr.number AND l.head_sha = $3
		        AND l.op <> 'merge' AND l.outcome = 'ok' AND l.requested_at < $4
		  WHERE pr.repo = $1 AND pr.number = $2`,
		repo, number, sha, before.UTC()).Scan(&l.Op, &l.Dropped, &l.Queued)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return l, fmt.Errorf("read landing of %s#%d: %w", repo, number, err)
	}
	return l, nil
}

// GatedRepos lists the repositories whose project has the review gate on.
func (s *Store) GatedRepos(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT m.repo FROM project_repos m JOIN projects p ON p.id = m.project_id
		  WHERE coalesce(p.settings->>'review_gate', 'off') <> 'off' ORDER BY m.repo`)
	if err != nil {
		return nil, fmt.Errorf("list gated repos: %w", err)
	}
	return collectRows(rows, "list gated repos", scanString)
}

// OpenPRNumbers lists the pull requests of repo that are open as far as Worklode
// knows.
func (s *Store) OpenPRNumbers(ctx context.Context, repo string) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT number FROM github_pull_requests WHERE repo = $1 AND state = 'open' ORDER BY number`, repo)
	if err != nil {
		return nil, fmt.Errorf("list open pull requests of %s: %w", repo, err)
	}
	return collectRows(rows, "list open pull requests of "+repo, func(r rowScanner) (int64, error) {
		var n int64
		return n, r.Scan(&n)
	})
}

// QueueEntryCommits lists the commits of the merge queue entries of repo that
// Worklode knows of, ended or not.
func (s *Store) QueueEntryCommits(ctx context.Context, repo string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT head_sha FROM github_merge_groups WHERE repo = $1 ORDER BY head_sha`, repo)
	if err != nil {
		return nil, fmt.Errorf("list merge queue entries of %s: %w", repo, err)
	}
	return collectRows(rows, "list merge queue entries of "+repo, scanString)
}

// StillApproved reports whether every pull request in heads is in a change that is
// approved there now.
func (s *Store) StillApproved(ctx context.Context, heads []model.ReviewHead) (ok bool, err error) {
	err = s.snapshot(ctx, func(db rowsQueryer) error {
		for _, h := range heads {
			c, p, err := changeOfPull(ctx, db, h.Repo, h.Number)
			if err != nil || c == nil || p.ReviewHead != h || c.Gate().State != "approved" {
				return err
			}
		}
		ok = true
		return nil
	})
	return ok, err
}
