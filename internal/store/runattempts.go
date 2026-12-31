package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// runAttempt is an attempt's row: the shape on the wire, and what only the
// store needs to keep its money and its lease right.
type runAttempt struct {
	model.RunAttempt
	leaseID   int64
	leaseOpen bool
	budget    int64
	reserved  int64
}

// ended reports whether the attempt is over for this run.
func (a *runAttempt) ended() bool { return a.EndedAt != nil }

// attemptSelect reads attempts, aliased a, the way scanAttempt expects.
var attemptSelect = `SELECT a.id, a.run_id, a.task_id, t.title, a.state, coalesce(a.park_reason, ''), a.note,
	a.repo, a.branch, a.worktree, a.head_sha, a.pr_number, a.merge_sha, a.saved_at, a.restarts, a.repairs,
	a.reruns, a.spent_micros, a.unconfirmed_micros, a.unspent_micros, a.started_at, a.updated_at, a.ended_at,
	a.lease_id, l.released_at IS NULL, a.budget_micros, a.reserved_micros,
	coalesce(e.branch, ''), coalesce(e.head_sha, ''), coalesce(e.pr_number, 0), coalesce(e.saved_at, ''),
	e.answered_at, coalesce((SELECT coalesce(nullif(w.note, ''), 'an earlier run left it for review') FROM run_attempts w
	                         WHERE w.task_id = a.task_id AND w.id < a.id AND a.pr_number > 0 AND w.pr_number = a.pr_number
	                           AND w.repo = a.repo AND w.park_reason = 'review' ORDER BY w.id DESC LIMIT 1), ''),
	a.needs_person IS NOT NULL, coalesce(a.needs_person, '{}')::text,
	la.park_reason = '` + string(model.ParkWaits) + `' AND NOT EXISTS (SELECT 1 FROM run_agents g
	                                 WHERE g.attempt_id = a.id AND g.purpose = 'build'),
	` + mergeOrder("a.task_id", "a.repo", "(a.merge_sha <> '' OR a.state IN ('merged', 'landed'))") + `
	FROM run_attempts a JOIN tasks t ON t.id = a.task_id JOIN leases l ON l.id = a.lease_id
	LEFT JOIN LATERAL (` + earlierWork + `) e ON true
	LEFT JOIN LATERAL (SELECT la.park_reason FROM run_attempts la WHERE la.task_id = a.task_id AND la.id < a.id
	                    ORDER BY la.id DESC LIMIT 1) la ON true `

// earlierWork finds what the attempts before attempt a left of its task: the
// branch and the saved copy of the last one that left anything, and the newest
// commit and pull request known on that branch, with the start of the attempt
// that pushed that commit. An attempt that goes on with a pull request begins
// with the head of the one before, so the first to have it pushed it. Work
// before a merge is no longer waiting for anybody. The query reads a.task_id
// and a.id.
const earlierWork = `WITH waiting AS (
		SELECT w.* FROM run_attempts w
		 WHERE w.task_id = a.task_id AND w.id < a.id AND w.state = 'parked'
		   AND w.id > (SELECT coalesce(max(m.id), 0) FROM run_attempts m
		                WHERE m.task_id = a.task_id AND m.id < a.id AND m.merge_sha <> ''))
	SELECT w.branch, w.saved_at,
	       (SELECT h.head_sha FROM waiting h WHERE h.branch = w.branch AND h.head_sha <> '' ORDER BY h.id DESC LIMIT 1) AS head_sha,
	       (SELECT p.pr_number FROM waiting p WHERE p.branch = w.branch AND p.pr_number <> 0 ORDER BY p.id DESC LIMIT 1) AS pr_number,
	       (SELECT h.started_at FROM waiting h WHERE h.branch = w.branch AND h.head_sha <> ''
	           AND NOT EXISTS (SELECT 1 FROM waiting n WHERE n.branch = h.branch AND n.id > h.id AND n.head_sha NOT IN ('', h.head_sha))
	         ORDER BY h.id LIMIT 1) AS answered_at
	  FROM waiting w WHERE w.head_sha <> '' OR w.saved_at <> '' ORDER BY w.id DESC LIMIT 1`

func scanAttempt(row rowScanner) (*runAttempt, error) {
	var a runAttempt
	var endedAt, answeredAt sql.NullTime
	var e model.EarlierWork
	var finished sql.NullBool
	var order []byte
	var judged bool
	var why string
	if err := row.Scan(&a.ID, &a.RunID, &a.Task, &a.TaskTitle, &a.State, &a.ParkReason, &a.Note,
		&a.Repo, &a.Branch, &a.Worktree, &a.HeadSHA, &a.PRNumber, &a.MergeSHA, &a.SavedAt, &a.Restarts, &a.Repairs,
		&a.Reruns, &a.SpentMicros, &a.UnconfirmedMicros, &a.UnspentMicros, &a.StartedAt, &a.UpdatedAt, &endedAt,
		&a.leaseID, &a.leaseOpen, &a.budget, &a.reserved, &e.Branch, &e.HeadSHA, &e.PRNumber, &e.SavedAt,
		&answeredAt, &e.Review, &judged, &why, &finished, &order); err != nil {
		return nil, err
	}
	if judged {
		reasons, err := scanTextArray(why)
		if err != nil {
			return nil, err
		}
		a.NeedsPerson = new(nonNil(reasons))
	}
	if err := json.Unmarshal(order, &a.MergeOrder); err != nil {
		return nil, fmt.Errorf("merge order of attempt %d: %w", a.ID, err)
	}
	if e.Branch != "" {
		e.AnsweredAt, e.Finished = utcPtr(answeredAt), finished.Bool
		a.Earlier = &e
	}
	a.StartedAt, a.UpdatedAt, a.EndedAt = a.StartedAt.UTC(), a.UpdatedAt.UTC(), utcPtr(endedAt)
	a.LeaseLost = !a.leaseOpen && !a.ended()
	return &a, nil
}

// runAgent is an agent launch's row.
type runAgent struct {
	model.RunAgent
	overspent int64
	tokenHash string
}

// agentColumns is the SELECT list scanAgent expects, over launches aliased g.
const (
	agentColumns = `g.id, g.attempt_id, g.purpose, coalesce(g.outcome, ''), g.reserved_micros,
	g.spent_micros, g.confirmed_micros, g.started_at, g.ended_at, g.overspent_micros, g.token_hash`
	agentSelect = `SELECT ` + agentColumns + ` FROM run_agents g `
)

func scanAgent(row rowScanner) (*runAgent, error) {
	var g runAgent
	var endedAt sql.NullTime
	if err := row.Scan(&g.ID, &g.AttemptID, &g.Purpose, &g.Outcome, &g.ReservedMicros,
		&g.SpentMicros, &g.ConfirmedMicros, &g.StartedAt, &endedAt, &g.overspent, &g.tokenHash); err != nil {
		return nil, err
	}
	g.StartedAt, g.EndedAt = g.StartedAt.UTC(), utcPtr(endedAt)
	return &g, nil
}

// runAttempts returns a run's attempts with their agents, oldest first.
func (s *Store) runAttempts(ctx context.Context, runID int64) ([]model.RunAttempt, error) {
	rows, err := s.db.QueryContext(ctx, attemptSelect+`WHERE a.run_id = $1 ORDER BY a.id`, runID)
	if err != nil {
		return nil, fmt.Errorf("attempts of run %d: %w", runID, err)
	}
	attempts, err := collectRows(rows, "attempts of a run", byValue(scanAttempt))
	if err != nil {
		return nil, err
	}
	rows, err = s.db.QueryContext(ctx,
		agentSelect+`JOIN run_attempts a ON a.id = g.attempt_id WHERE a.run_id = $1 ORDER BY g.id`, runID)
	if err != nil {
		return nil, fmt.Errorf("agents of run %d: %w", runID, err)
	}
	agents, err := groupRows(rows, "agents of a run", func(r rowScanner) (int64, model.RunAgent, error) {
		g, err := scanAgent(r)
		if err != nil {
			return 0, model.RunAgent{}, err
		}
		return g.AttemptID, g.RunAgent, nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]model.RunAttempt, len(attempts))
	for i, a := range attempts {
		out[i] = a.RunAttempt
		out[i].Agents = agents[a.ID]
	}
	return out, nil
}

// lockAttempt reads one attempt of a run under its row lock. The run is
// locked already.
func lockAttempt(tx *sql.Tx, runID, id int64) (*runAttempt, error) {
	a, err := scanAttempt(tx.QueryRow(attemptSelect+`WHERE a.id = $1 AND a.run_id = $2 FOR UPDATE OF a`, id, runID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("attempt %d of run %d: %w", id, runID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("lock attempt %d: %w", id, err)
	}
	return a, nil
}

// openAgent returns the attempt's launch that has not ended, or nil.
func openAgent(tx *sql.Tx, attemptID int64) (*runAgent, error) {
	g, err := scanAgent(tx.QueryRow(agentSelect+`WHERE g.attempt_id = $1 AND g.ended_at IS NULL`, attemptID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open agent of attempt %d: %w", attemptID, err)
	}
	return g, nil
}

// noAttempt carries the reason nothing was started out of a transaction that
// then rolls back. It is an answer, not a failure.
type noAttempt struct{ reason model.NoAttemptReason }

func (e *noAttempt) Error() string { return "nothing to start: " + string(e.reason) }

// errRepeated means the request was carried out before.
var errRepeated = errors.New("request already carried out")

// launch is one paid agent with its credential.
type launch struct {
	attempt *runAttempt
	agent   *runAgent
	token   string
}

// NextAttempt hands the runner the best task the run may take, claimed and
// with its first agent paid for, in one transaction. The reservation is all
// the task may cost, or what the run has left when that is less. A change that
// is finished and only waited for another task or its review needs no agent and
// gets none.
//
// The same request id returns the same attempt. Its first token cannot be read
// back, so a repeat gets a new one and the old one stops working. Once the run
// may start nothing, a repeat gets the reason and no token.
func (s *Store) NextAttempt(ctx context.Context, runID int64, in model.NextAttemptInput) (out *model.NextAttemptResponse, err error) {
	outcome := "none"
	defer func() { s.metrics.runStart("next", outcome, err) }()
	if in.RequestID == "" {
		return nil, &FieldError{"request_id", "is required"}
	}
	if err := s.expireRun(ctx, runID); err != nil {
		return nil, err
	}
	l, err := s.startNext(ctx, runID, in)
	if errors.Is(err, errRepeated) {
		l, err = s.repeatLaunch(ctx, runID, in.Epoch, 0, in.RequestID)
	}
	var none *noAttempt
	if errors.As(err, &none) {
		return &model.NextAttemptResponse{Reason: none.reason}, nil
	}
	if err != nil {
		return nil, err
	}
	out = &model.NextAttemptResponse{Attempt: &l.attempt.RunAttempt, TaskToken: l.token}
	if err := s.withGates(ctx, out.Attempt); err != nil {
		return nil, err // the runner asks again, with the same request id
	}
	if l.agent == nil {
		outcome = "finished"
		return out, nil
	}
	outcome, out.Agent = "ok", &l.agent.RunAgent
	return out, nil
}

func (s *Store) startNext(ctx context.Context, runID int64, in model.NextAttemptInput) (*launch, error) {
	var l *launch
	err := s.recordRunEvent(ctx, "cli", "run.attempt_started", runID, nil, func(tx *sql.Tx, eventID int64) error {
		run, err := lockRunFor(tx, runID, in.Epoch)
		if err != nil {
			return err
		}
		var repeated bool
		if err := tx.QueryRow(
			`SELECT EXISTS (SELECT 1 FROM run_attempts WHERE run_id = $1 AND request_id = $2)`, runID, in.RequestID,
		).Scan(&repeated); err != nil {
			return fmt.Errorf("look for request %s: %w", in.RequestID, err)
		}
		if repeated {
			return errRepeated
		}
		now := s.nowFn().UTC().Truncate(time.Second)
		if reason := runNoStart(run, s.nowFn()); reason != "" {
			return &noAttempt{reason}
		}
		// An attempt at work without an open agent is about to need one, so
		// it holds a place.
		var busy int
		if err := tx.QueryRow(
			`SELECT count(*) FROM run_attempts a WHERE a.run_id = $1 AND a.ended_at IS NULL
			    AND (a.state = 'working' OR EXISTS (SELECT 1 FROM run_agents g WHERE g.attempt_id = a.id AND g.ended_at IS NULL))`,
			runID).Scan(&busy); err != nil {
			return fmt.Errorf("count agents of run %d: %w", runID, err)
		}
		if busy >= run.Limits.MaxAgents {
			return &noAttempt{model.NoAttemptCapacity}
		}
		left := runLeft(run)
		if left <= 0 || 2*left < run.Limits.TaskMicros {
			return &noAttempt{model.NoAttemptBudget}
		}

		open, err := runPullRequests(ctx, tx, run)
		if err != nil {
			return err
		}
		if len(in.SentBack) > 0 {
			if err := countRequestsFromGate(ctx, tx, open); err != nil {
				return err
			}
		}
		sent := sentBack(open, in.SentBack)
		takes := takesOf(run, slices.Collect(maps.Keys(sent))...)
		ranked, err := eligibleForRun(ctx, tx, takes)
		if err != nil {
			return err
		}
		for _, c := range ranked {
			// It may have changed since the ranking read it.
			task, err := lockForRun(ctx, tx, takes, c.ID)
			if err != nil {
				return err
			}
			if task == nil {
				continue
			}
			if landing, err := landingAsked(ctx, tx, s.nowFn(), task.ID); err != nil {
				return err
			} else if landing {
				continue
			}
			err = inSavepoint(tx, "open_attempt", func() error {
				reserve := min(left, run.Limits.TaskMicros)
				if task.State == "in_review" && !slices.Contains(run.Limits.Tasks, task.ID) && !slices.Contains(takes.sentBack, task.ID) {
					reserve = 0 // finished: runRefusal has checked that nothing holds it now
				}
				l, err = s.openAttempt(ctx, tx, now, run, task, in.RequestID, reserve, eventID)
				return err
			})
			// One task that cannot be claimed must not stop the run.
			if errors.Is(err, errNotClaimed) {
				slog.Warn("an unattended run skips a task it cannot claim", "run", runID, "task", task.ID, "err", err)
				continue
			}
			if by := sent[task.ID].By; err == nil && by != "" {
				err = MergeEventPayload(tx, eventID, map[string]any{"sent_back_by": by})
			}
			return err
		}
		return &noAttempt{model.NoAttemptNoneReady}
	})
	if err != nil {
		return nil, err
	}
	return l, nil
}

// errNotClaimed is a claim that was refused, whatever the reason.
var errNotClaimed = errors.New("not claimed")

// inSavepoint runs f, and undoes what it did in tx when it fails.
func inSavepoint(tx *sql.Tx, name string, f func() error) error {
	if _, err := tx.Exec(`SAVEPOINT ` + name); err != nil {
		return fmt.Errorf("savepoint %s: %w", name, err)
	}
	if err := f(); err != nil {
		if _, undo := tx.Exec(`ROLLBACK TO SAVEPOINT ` + name); undo != nil {
			return errors.Join(err, fmt.Errorf("undo to %s: %w", name, undo))
		}
		return err
	}
	if _, err := tx.Exec(`RELEASE SAVEPOINT ` + name); err != nil {
		return fmt.Errorf("release savepoint %s: %w", name, err)
	}
	return nil
}

// openAttempt claims the locked task for the run and pays for its first agent.
// With nothing to reserve the change is finished, and there is no agent.
// errNotClaimed means that the task cannot be claimed.
func (s *Store) openAttempt(ctx context.Context, tx *sql.Tx, now time.Time, run *model.Run, task *model.Task,
	requestID string, reserve, eventID int64) (*launch, error) {
	if err := ensureActor(ctx, tx, SandboxActor, "agent", sandboxActorName); err != nil {
		return nil, err
	}
	if task.State == "in_progress" {
		// A person sent it back in Worklode, and nobody else works on it (runRefusal).
		if err := transitionKnown(tx, now, task.ID, task.State, task.State, "in_review", eventID); err != nil {
			return nil, err
		}
		task.State = "in_review"
	}
	worktree := fmt.Sprintf("run-%d/%s", run.ID, task.ID)
	lease, err := claimTx(tx, now, task.ID, task.State, SandboxActor, worktree, DefaultLeaseTTL, eventID)
	switch {
	case errors.Is(err, ErrLeased), errors.Is(err, ErrBlocked), errors.Is(err, ErrBadTransition), errors.Is(err, ErrNotFound):
		return nil, fmt.Errorf("%w: %w", errNotClaimed, err)
	case err != nil:
		return nil, err
	}
	var repo string
	if err := tx.QueryRow(`SELECT repo FROM project_repos WHERE project_id = $1`, task.Project).Scan(&repo); err != nil {
		return nil, fmt.Errorf("repository of task %s: %w", task.ID, err)
	}
	// Work an earlier run saved is on that run's branch, also when a later run
	// added nothing. The title may have changed since, so the name is not
	// worked out again.
	branch := BranchFor(task)
	err = tx.QueryRow(`SELECT e.branch FROM (SELECT $1::text AS task_id, $2::bigint AS id) a, LATERAL (`+earlierWork+`) e`,
		task.ID, int64(math.MaxInt64)).Scan(&branch)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("earlier work on task %s: %w", task.ID, err)
	}
	// A task in review goes on with the pull request of the last attempt, which
	// runRefusal has checked.
	var head string
	var pr int64
	if task.State == "in_review" {
		if err := tx.QueryRow(`SELECT head_sha, pr_number FROM run_attempts WHERE task_id = $1 ORDER BY id DESC LIMIT 1`,
			task.ID).Scan(&head, &pr); err != nil {
			return nil, fmt.Errorf("pull request of task %s: %w", task.ID, err)
		}
		if err := MergeEventPayload(tx, eventID, map[string]any{"pr_number": pr}); err != nil {
			return nil, err
		}
	}
	state := model.AttemptWorking
	if reserve == 0 {
		state = model.AttemptWaiting
	}
	var id int64
	if err := tx.QueryRow(
		`INSERT INTO run_attempts (run_id, task_id, request_id, lease_id, repo, branch, worktree, budget_micros,
		                           head_sha, pr_number, started_at, updated_at, state)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $11, $12) RETURNING id`,
		run.ID, task.ID, requestID, lease.ID, repo, branch, worktree, run.Limits.TaskMicros, head, pr, now, state).Scan(&id); err != nil {
		return nil, fmt.Errorf("insert attempt on %s: %w", task.ID, err)
	}
	if reserve == 0 {
		a, err := lockAttempt(tx, run.ID, id)
		if err != nil {
			return nil, err
		}
		return &launch{attempt: a}, MergeEventPayload(tx, eventID, map[string]any{"task": a.Task, "attempt": a.ID, "state": state})
	}
	return s.openLaunch(ctx, tx, now, run.ID, id, requestID, model.AgentBuild, reserve, eventID)
}

// openLaunch reserves the money for one agent on the run and the attempt, and
// gives it a token for its task. The two CHECK constraints refuse a
// reservation that does not fit.
func (s *Store) openLaunch(ctx context.Context, tx *sql.Tx, now time.Time, runID, attemptID int64, requestID string,
	purpose model.AgentPurpose, reserve, eventID int64) (*launch, error) {
	for table, id := range map[string]int64{"runs": runID, "run_attempts": attemptID} {
		if _, err := tx.ExecContext(ctx,
			`UPDATE `+table+` SET reserved_micros = reserved_micros + $2 WHERE id = $1`, id, reserve); err != nil {
			return nil, fmt.Errorf("reserve %d on %s %d: %w", reserve, table, id, err)
		}
	}
	a, err := lockAttempt(tx, runID, attemptID)
	if err != nil {
		return nil, err
	}
	if purpose == model.AgentBuild && a.Earlier != nil {
		a.Earlier.Finished = false // it was read before the launch below, which says so
	}
	token, err := mintRunToken(ctx, tx, now, a)
	if err != nil {
		return nil, err
	}
	g, err := scanAgent(tx.QueryRowContext(ctx,
		`WITH g AS (INSERT INTO run_agents (attempt_id, request_id, purpose, reserved_micros, token_hash, started_at)
		            VALUES ($1, $2, $3, $4, $5, $6) RETURNING *) SELECT `+agentColumns+` FROM g`,
		attemptID, requestID, purpose, reserve, sha256Hex(token), now))
	if err != nil {
		if isUniqueViolationOn(err, "run_agents_one_open") {
			return nil, fmt.Errorf("an agent is still open on %s: %w", a.Task, ErrRunConflict)
		}
		return nil, fmt.Errorf("insert agent on attempt %d: %w", attemptID, err)
	}
	if err := MergeEventPayload(tx, eventID, map[string]any{
		"task": a.Task, "attempt": a.ID, "agent": g.ID, "purpose": purpose, "reserved_micros": reserve,
	}); err != nil {
		return nil, err
	}
	return &launch{attempt: a, agent: g, token: token}, nil
}

// mintRunToken makes the only Worklode credential an agent gets: it is bound
// to the attempt's task and lives as long as the lease. Its description names
// the person who started the run (WL-REQ-48, WL-REQ-1568).
func mintRunToken(ctx context.Context, tx *sql.Tx, now time.Time, a *runAttempt) (string, error) {
	var expires time.Time
	var person string
	if err := tx.QueryRow(`SELECT l.expires_at, r.authorized_by FROM leases l, runs r WHERE l.id = $1 AND r.id = $2`,
		a.leaseID, a.RunID).Scan(&expires, &person); err != nil {
		return "", fmt.Errorf("lease and run of attempt %d: %w", a.ID, err)
	}
	about := fmt.Sprintf("run %d, attempt %d, started by %s", a.RunID, a.ID, person)
	return createTaskToken(ctx, tx, now, SandboxActor, a.Task, about, expires)
}

func revokeToken(tx *sql.Tx, now time.Time, hash string) error {
	if _, err := tx.Exec(`UPDATE tokens SET revoked_at = $2 WHERE token_hash = $1 AND revoked_at IS NULL`,
		hash, now.UTC()); err != nil {
		return fmt.Errorf("revoke run token: %w", err)
	}
	return nil
}

// repeatLaunch answers a request that was carried out before. attemptID is 0
// when the request opened the attempt itself.
func (s *Store) repeatLaunch(ctx context.Context, runID, epoch, attemptID int64, requestID string) (*launch, error) {
	var l launch
	err := s.recordRunEvent(ctx, "cli", "run.token_replaced", runID, nil, func(tx *sql.Tx, eventID int64) error {
		run, err := lockRunFor(tx, runID, epoch)
		if err != nil {
			return err
		}
		if attemptID == 0 {
			if err := tx.QueryRow(`SELECT id FROM run_attempts WHERE run_id = $1 AND request_id = $2`,
				runID, requestID).Scan(&attemptID); err != nil {
				return fmt.Errorf("attempt of request %s: %w", requestID, err)
			}
		}
		if l.attempt, err = lockAttempt(tx, runID, attemptID); err != nil {
			return err
		}
		l.agent, err = scanAgent(tx.QueryRow(agentSelect+`WHERE g.attempt_id = $1 AND g.request_id = $2`, attemptID, requestID))
		if errors.Is(err, sql.ErrNoRows) {
			return errRunUnchanged // a finished change, which has no agent
		}
		if err != nil {
			return fmt.Errorf("agent of request %s: %w", requestID, err)
		}
		if l.agent.EndedAt != nil {
			return errRunUnchanged // over: the caller sees how it ended, and gets no token
		}
		now := s.nowFn().UTC().Truncate(time.Second)
		if reason := runNoStart(run, s.nowFn()); reason != "" {
			return &noAttempt{reason}
		}
		if !l.attempt.leaseOpen {
			return fmt.Errorf("somebody took task %s: %w", l.attempt.Task, ErrLeased)
		}
		// The new token locks the task, so it comes first (see closeLease).
		if l.token, err = mintRunToken(ctx, tx, now, l.attempt); err != nil {
			return err
		}
		if err := revokeToken(tx, now, l.agent.tokenHash); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE run_agents SET token_hash = $2 WHERE id = $1`, l.agent.ID, sha256Hex(l.token)); err != nil {
			return fmt.Errorf("replace token of agent %d: %w", l.agent.ID, err)
		}
		return MergeEventPayload(tx, eventID, map[string]any{"task": l.attempt.Task, "attempt": attemptID, "agent": l.agent.ID})
	})
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// StartAgent pays for one more launch on a task the run holds. A repair counts
// against the run's repairs. A resume counts against its restarts when the
// launch before it crashed or hung, and costs nothing after an outage, a stop
// or empty money, which say nothing about the task. The reservation is
// what the task or the run has left, whichever is less, and at least
// minLaunchMicros.
func (s *Store) StartAgent(ctx context.Context, runID, attemptID int64, in model.StartAgentInput) (out *model.StartAgentResponse, err error) {
	outcome := "none"
	defer func() { s.metrics.runStart("agent", outcome, err) }()
	if in.RequestID == "" {
		return nil, &FieldError{"request_id", "is required"}
	}
	switch in.Purpose {
	case model.AgentResume, model.AgentRepair, model.AgentRebase:
	default:
		return nil, &FieldError{"purpose", fmt.Sprintf("must be resume, repair or rebase, not %q", in.Purpose)}
	}
	if err := s.expireRun(ctx, runID); err != nil {
		return nil, err
	}
	l, err := s.startAgent(ctx, runID, attemptID, in)
	if errors.Is(err, errRepeated) {
		l, err = s.repeatLaunch(ctx, runID, in.Epoch, attemptID, in.RequestID)
	}
	var none *noAttempt
	if errors.As(err, &none) {
		return &model.StartAgentResponse{Reason: none.reason}, nil
	}
	if err != nil {
		return nil, err
	}
	outcome = "ok"
	return &model.StartAgentResponse{Agent: &l.agent.RunAgent, TaskToken: l.token}, nil
}

func (s *Store) startAgent(ctx context.Context, runID, attemptID int64, in model.StartAgentInput) (*launch, error) {
	var l *launch
	err := s.recordRunEvent(ctx, "cli", "run.agent_started", runID, nil, func(tx *sql.Tx, eventID int64) error {
		run, err := lockRunFor(tx, runID, in.Epoch)
		if err != nil {
			return err
		}
		a, err := lockAttempt(tx, runID, attemptID)
		if err != nil {
			return err
		}
		var repeated bool
		var open int
		if err := tx.QueryRow(
			`SELECT EXISTS (SELECT 1 FROM run_agents WHERE attempt_id = $2 AND request_id = $3),
			        (SELECT count(*) FROM run_agents g JOIN run_attempts a ON a.id = g.attempt_id
			          WHERE a.run_id = $1 AND g.ended_at IS NULL)`,
			runID, attemptID, in.RequestID).Scan(&repeated, &open); err != nil {
			return fmt.Errorf("agents of run %d: %w", runID, err)
		}
		if repeated {
			return errRepeated
		}
		if reason := runNoStart(run, s.nowFn()); reason != "" {
			return &noAttempt{reason}
		}
		counter, err := launchCounter(tx, attemptID, in.Purpose)
		if err != nil {
			return err
		}
		switch {
		case a.ended() || a.State == model.AttemptMerged:
			return fmt.Errorf("the attempt on %s is %s: %w", a.Task, a.State, ErrRunConflict)
		case !a.leaseOpen:
			return fmt.Errorf("somebody took task %s: %w", a.Task, ErrLeased)
		case counter == "restarts" && a.Restarts >= run.Limits.MaxRestarts,
			counter == "repairs" && a.Repairs >= run.Limits.MaxRepairs:
			return fmt.Errorf("task %s has used all the %s the run allows: %w", a.Task, counter, ErrRunConflict)
		}
		if g, err := openAgent(tx, attemptID); err != nil {
			return err
		} else if g != nil {
			return fmt.Errorf("agent %d is still open on %s: %w", g.ID, a.Task, ErrRunConflict)
		}
		if open >= run.Limits.MaxAgents {
			return &noAttempt{model.NoAttemptCapacity}
		}
		reserve := min(runLeft(run), a.budget-(a.SpentMicros-a.UnspentMicros)-a.reserved)
		if reserve < minLaunchMicros {
			return &noAttempt{model.NoAttemptBudget}
		}
		now := s.nowFn().UTC().Truncate(time.Second)
		if counter != "" {
			if _, err := tx.Exec(`UPDATE run_attempts SET `+counter+` = `+counter+` + 1 WHERE id = $1`, attemptID); err != nil {
				return fmt.Errorf("count %s of attempt %d: %w", counter, attemptID, err)
			}
		}
		if _, err := tx.Exec(`UPDATE run_attempts SET state = 'working', updated_at = $2 WHERE id = $1`, attemptID, now); err != nil {
			return fmt.Errorf("attempt %d to working: %w", attemptID, err)
		}
		l, err = s.openLaunch(ctx, tx, now, runID, attemptID, in.RequestID, in.Purpose, reserve, eventID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return l, nil
}

// launchCounter is the column of run_attempts that a launch for purpose counts
// in, or "" when it is free. The attempt is locked and none of its launches is
// open, or the caller refuses the launch anyway.
func launchCounter(tx *sql.Tx, attemptID int64, purpose model.AgentPurpose) (string, error) {
	switch purpose {
	case model.AgentRepair:
		return "repairs", nil
	case model.AgentResume:
	default:
		return "", nil
	}
	var last model.AgentOutcome
	err := tx.QueryRow(`SELECT outcome FROM run_agents WHERE attempt_id = $1 AND ended_at IS NOT NULL
	                     ORDER BY id DESC LIMIT 1`, attemptID).Scan(&last)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("last launch of attempt %d: %w", attemptID, err)
	}
	if last == model.AgentCrashed || last == model.AgentHung {
		return "restarts", nil
	}
	return "", nil
}

// agentOutcomes are the ways a launch can end.
var agentOutcomes = []model.AgentOutcome{model.AgentDone, model.AgentBlocked, model.AgentCrashed,
	model.AgentHung, model.AgentBroke, model.AgentKilled}

// ReportAgent records what a launch has spent, and with an Outcome ends it:
// the reservation is given back and the spend settled on the run and the
// attempt in the same transaction. The spend is a running total, so a smaller
// number than before is an old report and changes nothing. An ended launch is
// returned as it is.
//
// With SpentUnknown the launch ends as it does in SweepRuns: the whole
// reservation is charged, and SpentMicros is only what is certain.
//
// The meter must keep an agent inside its reservation. Should it fail, the
// books stay at the reservation, and the excess is kept apart, counts against
// what the run has left, and is logged as an error. A report without an
// outcome is then refused with ErrOverReservation, so the runner ends the
// launch.
func (s *Store) ReportAgent(ctx context.Context, runID, agentID int64, in model.ReportAgentInput) (out *model.RunAgent, err error) {
	defer func() { s.metrics.runOp("report", err) }()
	if in.SpentMicros < 0 {
		return nil, &FieldError{"spent_micros", "must not be negative"}
	}
	if in.Outcome != "" && !slices.Contains(agentOutcomes, in.Outcome) {
		return nil, &FieldError{"outcome", fmt.Sprintf("unknown outcome %q", in.Outcome)}
	}
	if in.SpentUnknown && in.Outcome == "" {
		return nil, &FieldError{"spent_unknown", "needs an outcome: the cost of a running agent is never final"}
	}
	var g *runAgent
	var task string
	report := func(tx *sql.Tx, eventID int64) error {
		if _, err := lockRunFor(tx, runID, in.Epoch); err != nil {
			return err
		}
		a, err := attemptOfAgent(tx, runID, agentID)
		if err != nil {
			return err
		}
		task = a.Task
		if g, err = scanAgent(tx.QueryRow(agentSelect+`WHERE g.id = $1`, agentID)); err != nil {
			return fmt.Errorf("agent %d: %w", agentID, err)
		}
		if g.EndedAt != nil {
			return errRunUnchanged
		}
		if err := chargeAgent(tx, a, g, in.SpentMicros); err != nil {
			return err
		}
		if in.Outcome == "" {
			return nil
		}
		if in.SpentUnknown {
			if err := confirmSpend(tx, runID, []model.AgentSpend{{Agent: g.ID, ConfirmedMicros: in.SpentMicros}}); err != nil {
				return err
			}
			return s.settleUnknown(tx, s.nowFn(), a, g, in.Outcome, eventID)
		}
		return s.settleAgent(tx, s.nowFn(), a, g, in.Outcome, eventID)
	}
	if in.Outcome == "" {
		err = s.Tx(ctx, func(tx *sql.Tx) error { return report(tx, 0) })
		if errors.Is(err, errRunUnchanged) {
			err = nil
		}
	} else {
		err = s.recordRunEvent(ctx, "cli", "run.agent_ended", runID, nil, report)
	}
	if err != nil {
		return nil, err
	}
	if g.overspent > 0 {
		if err := s.recordOverspend(ctx, runID, task, g); err != nil {
			return nil, err
		}
		if g.EndedAt == nil {
			return nil, fmt.Errorf("agent %d reported %d, %d more than its reservation: %w",
				agentID, g.ReservedMicros+g.overspent, g.overspent, ErrOverReservation)
		}
	}
	return &g.RunAgent, nil
}

func attemptOfAgent(tx *sql.Tx, runID, agentID int64) (*runAttempt, error) {
	var attemptID int64
	err := tx.QueryRow(`SELECT attempt_id FROM run_agents WHERE id = $1`, agentID).Scan(&attemptID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("agent %d of run %d: %w", agentID, runID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("attempt of agent %d: %w", agentID, err)
	}
	return lockAttempt(tx, runID, attemptID)
}

// chargeAgent raises an open launch's spend to spent, at most to its
// reservation, and puts what is above on the run's overspend. g is updated.
func chargeAgent(tx *sql.Tx, a *runAttempt, g *runAgent, spent int64) error {
	within := max(g.SpentMicros, min(spent, g.ReservedMicros))
	over := max(g.overspent, spent-g.ReservedMicros)
	if within == g.SpentMicros && over == g.overspent {
		return nil
	}
	if _, err := tx.Exec(`UPDATE run_agents SET spent_micros = $2, overspent_micros = $3 WHERE id = $1`,
		g.ID, within, over); err != nil {
		return fmt.Errorf("charge agent %d: %w", g.ID, err)
	}
	if over > g.overspent {
		if _, err := tx.Exec(`UPDATE runs SET overspent_micros = overspent_micros + $2 WHERE id = $1`,
			a.RunID, over-g.overspent); err != nil {
			return fmt.Errorf("record overspend of run %d: %w", a.RunID, err)
		}
	}
	g.SpentMicros, g.overspent = within, over
	return nil
}

// confirmSpend records what open launches of the run have spent for certain,
// and the most they can have spent, both at most their reservations. A number
// below an earlier one, and one for any other launch, changes nothing. The run
// is locked.
func confirmSpend(tx *sql.Tx, runID int64, spends []model.AgentSpend) error {
	for _, c := range spends {
		if _, err := tx.Exec(
			`UPDATE run_agents g SET confirmed_micros = greatest(g.confirmed_micros, least($3, g.reserved_micros)),
			        spent_micros = greatest(g.spent_micros, least($3, g.reserved_micros)),
			        ceiling_micros = CASE WHEN $4 > 0 THEN least(greatest(g.ceiling_micros, $4), g.reserved_micros)
			                              ELSE g.ceiling_micros END
			   FROM run_attempts a
			  WHERE a.id = g.attempt_id AND a.run_id = $1 AND g.id = $2 AND g.ended_at IS NULL
			    AND (g.confirmed_micros < $3 OR coalesce(g.ceiling_micros, 0) < $4)`,
			runID, c.Agent, c.ConfirmedMicros, c.CeilingMicros); err != nil {
			return fmt.Errorf("confirm the spend of agent %d: %w", c.Agent, err)
		}
	}
	return nil
}

// settleUnknown ends a launch whose final cost nobody knows. The run pays its
// whole reservation, which it cannot have passed, and what is above its
// confirmed spend is noted as unconfirmed. What is above its ceiling it cannot
// have spent either, so that part leaves the task's own limit alone. g and a
// are updated.
func (s *Store) settleUnknown(tx *sql.Tx, now time.Time, a *runAttempt, g *runAgent, outcome model.AgentOutcome, eventID int64) error {
	reported := g.SpentMicros
	if err := chargeAgent(tx, a, g, g.ReservedMicros); err != nil {
		return err
	}
	var ceiling sql.NullInt64
	if err := tx.QueryRow(`SELECT confirmed_micros, ceiling_micros FROM run_agents WHERE id = $1`, g.ID).Scan(&g.ConfirmedMicros, &ceiling); err != nil {
		return fmt.Errorf("confirmed spend of agent %d: %w", g.ID, err)
	}
	if err := s.endAgent(tx, now, a, g, outcome, eventID); err != nil || !ceiling.Valid {
		return err
	}
	unspent := g.ReservedMicros - max(ceiling.Int64, reported, g.ConfirmedMicros)
	if _, err := tx.Exec(`UPDATE run_attempts SET unspent_micros = unspent_micros + $2 WHERE id = $1`, a.ID, unspent); err != nil {
		return fmt.Errorf("unspent money of agent %d: %w", g.ID, err)
	}
	a.UnspentMicros += unspent
	return MergeEventPayload(tx, eventID, map[string]any{"unspent_micros": unspent})
}

// settleAgent ends a launch whose cost is known. g and a are updated.
func (s *Store) settleAgent(tx *sql.Tx, now time.Time, a *runAttempt, g *runAgent, outcome model.AgentOutcome, eventID int64) error {
	g.ConfirmedMicros = g.SpentMicros
	return s.endAgent(tx, now, a, g, outcome, eventID)
}

// endAgent ends a launch: its spend becomes the run's and the attempt's, the
// rest of its reservation is free again, and its token stops working. g and a
// are updated.
func (s *Store) endAgent(tx *sql.Tx, now time.Time, a *runAttempt, g *runAgent, outcome model.AgentOutcome, eventID int64) error {
	now = now.UTC().Truncate(time.Second)
	if _, err := tx.Exec(`UPDATE run_agents SET outcome = $2, ended_at = $3, confirmed_micros = $4 WHERE id = $1`,
		g.ID, outcome, now, g.ConfirmedMicros); err != nil {
		return fmt.Errorf("end agent %d: %w", g.ID, err)
	}
	unconfirmed := g.SpentMicros - g.ConfirmedMicros
	for table, id := range map[string]int64{"runs": a.RunID, "run_attempts": a.ID} {
		if _, err := tx.Exec(
			`UPDATE `+table+` SET reserved_micros = reserved_micros - $2, spent_micros = spent_micros + $3,
			        unconfirmed_micros = unconfirmed_micros + $4 WHERE id = $1`,
			id, g.ReservedMicros, g.SpentMicros, unconfirmed); err != nil {
			return fmt.Errorf("settle agent %d on %s %d: %w", g.ID, table, id, err)
		}
	}
	if err := revokeToken(tx, now, g.tokenHash); err != nil {
		return err
	}
	g.Outcome, g.EndedAt = outcome, &now
	a.reserved -= g.ReservedMicros
	a.SpentMicros += g.SpentMicros
	a.UnconfirmedMicros += unconfirmed
	s.metrics.runAgentEnded(g.Purpose, outcome, g.SpentMicros)
	return MergeEventPayload(tx, eventID, map[string]any{
		"task": a.Task, "attempt": a.ID, "agent": g.ID, "outcome": outcome, "spent_micros": g.SpentMicros,
		"unconfirmed_micros": unconfirmed,
	})
}

// recordOverspend makes an overspend impossible to miss: an error in the log,
// a counter, and one event per launch, whatever number of reports show it.
func (s *Store) recordOverspend(ctx context.Context, runID int64, task string, g *runAgent) error {
	payload, err := EventPayload(map[string]any{
		"run": runID, "task": task, "attempt": g.AttemptID, "agent": g.ID,
		"reserved_micros": g.ReservedMicros, "overspent_micros": g.overspent,
	})
	if err != nil {
		return err
	}
	_, first, err := s.RecordEvent(ctx, "system", fmt.Sprintf("run-overspent-%d", g.ID), "run.overspent", payload, nil)
	if err != nil {
		return err
	}
	if first {
		s.metrics.runOverspend()
		slog.Error("an agent spent more than was reserved for it: the runner's meter is wrong",
			"run", runID, "task", task, "agent", g.ID,
			"reserved_micros", g.ReservedMicros, "overspent_micros", g.overspent)
	}
	return nil
}

// attemptStates and parkReasons are the values the runner may set.
var (
	attemptStates = []model.AttemptState{model.AttemptWorking, model.AttemptWaiting, model.AttemptMerging,
		model.AttemptMerged, model.AttemptLanded, model.AttemptParked}
	parkReasons = []model.ParkReason{model.ParkReview, model.ParkMergeOff, model.ParkChecks, model.ParkConflict,
		model.ParkCrashed, model.ParkUnsaved, model.ParkTaskBudget, model.ParkBudget, model.ParkBlocked, model.ParkClosed,
		model.ParkTaken, model.ParkDeploy, model.ParkStopped, model.ParkNoChange, model.ParkOutage,
		model.ParkWaits}
)

// UpdateAttempt records what the runner found or did. A write that changes
// nothing is accepted, so a repeat after a lost reply is safe.
//
// Asking for merging is the runner's leave to merge, and each time anew: it is
// refused once the run has ended, its time is up or a person has ended the
// lease, while another task holds the merge (MergeOrder), while a review gate
// that is enforced has not approved the commit, and always when the run may not
// merge. So after a stop, no merge can start. Landed and parked end the attempt
// and close its lease, and need its last agent to be settled. After that only
// Note and SavedAt can still change.
func (s *Store) UpdateAttempt(ctx context.Context, runID, attemptID int64, in model.UpdateAttemptInput) (out *model.RunAttempt, err error) {
	defer func() { s.metrics.runOp("attempt", err) }()
	if in.State != nil && !slices.Contains(attemptStates, *in.State) {
		return nil, &FieldError{"state", fmt.Sprintf("unknown state %q", *in.State)}
	}
	parks := in.State != nil && *in.State == model.AttemptParked
	if parks != (in.ParkReason != nil) || parks && !slices.Contains(parkReasons, *in.ParkReason) {
		return nil, &FieldError{"park_reason", "state parked needs a known reason, and no other state has one"}
	}
	if in.PRNumber != nil && *in.PRNumber < 0 {
		return nil, &FieldError{"pr_number", "must not be negative"}
	}
	if in.Reruns != nil && *in.Reruns < 0 {
		return nil, &FieldError{"reruns", "must not be negative"}
	}
	if err := s.expireRun(ctx, runID); err != nil {
		return nil, err
	}
	typ := "run.attempt_changed"
	if parks || in.State != nil && *in.State == model.AttemptLanded {
		typ = "run.attempt_ended"
	}
	var a *runAttempt
	err = s.recordRunEvent(ctx, "cli", typ, runID, nil, func(tx *sql.Tx, eventID int64) error {
		run, err := lockRunFor(tx, runID, in.Epoch)
		if err != nil {
			return err
		}
		if a, err = lockAttempt(tx, runID, attemptID); err != nil {
			return err
		}
		was := *a
		apply(&a.State, in.State)
		apply(&a.ParkReason, in.ParkReason)
		apply(&a.Note, in.Note)
		if in.HeadSHA != nil && *in.HeadSHA != a.HeadSHA {
			a.NeedsPerson = nil // that was about the last commit
		}
		apply(&a.HeadSHA, in.HeadSHA)
		if in.NeedsPerson != nil {
			a.NeedsPerson = new(runReasons(*in.NeedsPerson))
		}
		apply(&a.PRNumber, in.PRNumber)
		apply(&a.MergeSHA, in.MergeSHA)
		apply(&a.SavedAt, in.SavedAt)
		apply(&a.Reruns, in.Reruns)
		if in.State != nil && *in.State == model.AttemptMerging && !was.ended() {
			if err := mayMerge(run, &was, s.nowFn()); err != nil {
				return err
			}
			if err := s.gateLetsMerge(ctx, tx, a); err != nil {
				return err
			}
		}
		if attemptFacts(a) == attemptFacts(&was) {
			return errRunUnchanged
		}
		if err := checkAttemptChange(tx, &was, a); err != nil {
			return err
		}
		return s.saveAttempt(tx, s.nowFn(), &was, a, eventID)
	})
	if err != nil {
		return nil, err
	}
	return &a.RunAttempt, s.withGates(ctx, &a.RunAttempt)
}

// apply sets dst to *v when the caller sent v.
func apply[T any](dst *T, v *T) {
	if v != nil {
		*dst = *v
	}
}

// facts are the columns UpdateAttempt may write, comparable as one value.
type facts struct {
	state                          model.AttemptState
	reason                         model.ParkReason
	note, head, merge, saved, repo string
	needsPerson                    string
	pr                             int64
	reruns                         int
}

func attemptFacts(a *runAttempt) facts {
	f := facts{state: a.State, reason: a.ParkReason, note: a.Note, head: a.HeadSHA, merge: a.MergeSHA,
		saved: a.SavedAt, repo: a.Repo, pr: a.PRNumber, reruns: a.Reruns}
	if a.NeedsPerson != nil {
		f.needsPerson = "said:" + strings.Join(*a.NeedsPerson, "\n") // a reason is one line
	}
	return f
}

// mayMerge refuses leave to merge the open attempt a.
func mayMerge(run *model.Run, a *runAttempt, now time.Time) error {
	if reason := runNoStart(run, now); reason != "" {
		return fmt.Errorf("run %d may not merge any more (%s): %w", run.ID, reason, ErrRunConflict)
	}
	if !run.Limits.MayMerge {
		return fmt.Errorf("run %d may not merge: %w", run.ID, ErrRunConflict)
	}
	if !a.leaseOpen {
		return fmt.Errorf("somebody took task %s: %w", a.Task, ErrLeased)
	}
	if a.Earlier != nil && a.Earlier.Review != "" {
		return fmt.Errorf("pull request #%d of task %s was left for a person's review, and no run merges it: %w",
			a.PRNumber, a.Task, ErrRunConflict)
	}
	if held := a.MergeOrder.WaitsFor; len(held) > 0 {
		waits := make([]string, len(held))
		for i, w := range held {
			waits[i] = w.Task + " to be " + string(w.Needs)
			if w.Needs == model.NeedsLook {
				waits[i] = "a look at whether " + w.Task + " is deployed"
			}
			if w.Parent != "" {
				waits[i] += " (it is part of " + w.Parent + ", which has a deployDependsOn edge to " + w.Task + ")"
			}
		}
		return fmt.Errorf("task %s may not merge yet: it waits for %s: %w", a.Task, strings.Join(waits, ", "), ErrRunConflict)
	}
	return nil
}

// checkAttemptChange refuses a change the attempt does not allow.
func checkAttemptChange(tx *sql.Tx, was, a *runAttempt) error {
	if was.ended() {
		late := attemptFacts(was)
		late.note, late.saved = a.Note, a.SavedAt
		if attemptFacts(a) != late {
			return fmt.Errorf("the attempt on %s has ended as %s: %w", a.Task, was.State, ErrRunConflict)
		}
		return nil
	}
	if a.State == was.State {
		return nil
	}
	if was.State == model.AttemptMerged && a.State != model.AttemptLanded && a.State != model.AttemptParked {
		return fmt.Errorf("task %s has merged and cannot go back to %s: %w", a.Task, a.State, ErrRunConflict)
	}
	if a.State == model.AttemptLanded || a.State == model.AttemptParked {
		if g, err := openAgent(tx, a.ID); err != nil {
			return err
		} else if g != nil {
			return fmt.Errorf("agent %d is still open on %s; report its end first: %w", g.ID, a.Task, ErrRunConflict)
		}
	}
	return nil
}

// saveAttempt writes a's new facts, ends it when its state is final, and lets
// the task follow. a is updated.
func (s *Store) saveAttempt(tx *sql.Tx, now time.Time, was, a *runAttempt, eventID int64) error {
	now = now.UTC().Truncate(time.Second)
	ends := !was.ended() && (a.State == model.AttemptLanded || a.State == model.AttemptParked)
	a.UpdatedAt = now
	if ends {
		a.EndedAt, a.LeaseLost = &now, false
	}
	if _, err := tx.Exec(
		`UPDATE run_attempts SET state = $2, park_reason = $3, note = $4, head_sha = $5, pr_number = $6,
		        merge_sha = $7, saved_at = $8, reruns = $9, updated_at = $10, ended_at = $11, needs_person = $12::text[]
		  WHERE id = $1`,
		a.ID, a.State, nullText(string(a.ParkReason)), a.Note, a.HeadSHA, a.PRNumber,
		a.MergeSHA, a.SavedAt, a.Reruns, now, a.EndedAt, a.NeedsPerson); err != nil {
		return fmt.Errorf("update attempt %d: %w", a.ID, err)
	}
	fields := map[string]any{"task": a.Task, "attempt": a.ID, "state": a.State}
	if a.ParkReason != "" {
		fields["reason"] = a.ParkReason
	}
	if a.Note != "" {
		fields["note"] = a.Note
	}
	if a.NeedsPerson != nil && attemptFacts(a).needsPerson != attemptFacts(was).needsPerson {
		fields["head_sha"], fields["needs_person"] = a.HeadSHA, *a.NeedsPerson
	}
	if err := MergeEventPayload(tx, eventID, fields); err != nil {
		return err
	}
	if ends {
		result := string(a.ParkReason)
		if result == "" {
			result = string(a.State)
		}
		s.metrics.runAttemptEnded(result)
	}
	if was.ended() {
		return nil
	}
	return followAttempt(tx, now, a, eventID)
}

// followAttempt moves the task where its attempt is: to review once there is
// a pull request, to merged once it has merged. GitHub's webhook moves it too;
// whichever comes second finds nothing to do. When the attempt has ended it
// closes the lease, which puts a task without a pull request back to ready.
//
// Once somebody has ended the lease, the task is theirs, and stays as they
// left it.
func followAttempt(tx *sql.Tx, now time.Time, a *runAttempt, eventID int64) error {
	state, held, err := lockHeld(tx, a)
	if err != nil || !held {
		return err
	}
	if err := moveAttemptTask(tx, now, a, state, eventID); err != nil || !a.ended() {
		return err
	}
	return closeLease(tx, now, a.leaseID, a.Task, true, eventID)
}

// moveAttemptTask moves the attempt's task, which is locked and in state, to
// review or to merged.
func moveAttemptTask(tx *sql.Tx, now time.Time, a *runAttempt, state string, eventID int64) error {
	// The state of a task with children follows them (WL-REQ-90).
	if container, err := hasChildren(tx, a.Task); err != nil || container {
		return err
	}
	if a.State != model.AttemptMerged && a.State != model.AttemptLanded && a.MergeSHA == "" {
		if a.PRNumber > 0 && state == "in_progress" {
			return transitionKnown(tx, now, a.Task, state, state, "in_review", eventID)
		}
		return nil
	}
	if slices.Contains([]string{"ready", "in_progress", "in_review"}, state) {
		if err := transitionKnown(tx, now, a.Task, state, state, "merged", eventID); err != nil {
			return err
		}
	}
	if a.MergeSHA == "" {
		return nil
	}
	return recordRunMerge(tx, now, a)
}

// recordRunMerge notes that the attempt's merge is on the default branch, which
// is what a deployDependsOn edge on its task waits for (deploySatisfied). A
// server that GitHub tells of pull requests hears it from the push, in the order
// the commits landed, so there it does nothing.
func recordRunMerge(tx *sql.Tx, now time.Time, a *runAttempt) error {
	var heard bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM github_pull_requests WHERE repo = $1 AND number = $2)`,
		a.Repo, a.PRNumber).Scan(&heard); err != nil {
		return fmt.Errorf("look up %s#%d: %w", a.Repo, a.PRNumber, err)
	}
	if heard {
		return nil
	}
	if _, err := AppendMainCommit(tx, a.Repo, a.MergeSHA, now); err != nil {
		return err
	}
	return InsertTaskCommit(tx, TaskCommit{TaskID: a.Task, Repo: a.Repo, SHA: a.MergeSHA, Source: "local_merge", SeenAt: now})
}

// lockHeld locks the attempt's task and then its lease (see closeLease), and
// returns the task's state and whether the lease is still open.
func lockHeld(tx *sql.Tx, a *runAttempt) (state string, held bool, err error) {
	if err := tx.QueryRow(`SELECT state FROM tasks WHERE id = $1 FOR UPDATE`, a.Task).Scan(&state); err != nil {
		return "", false, fmt.Errorf("lock task %s: %w", a.Task, err)
	}
	if err := tx.QueryRow(`SELECT released_at IS NULL FROM leases WHERE id = $1 FOR UPDATE`, a.leaseID).Scan(&held); err != nil {
		return "", false, fmt.Errorf("lock lease %d: %w", a.leaseID, err)
	}
	return state, held, nil
}
