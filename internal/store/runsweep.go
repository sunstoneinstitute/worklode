package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// abandonedAttempt is true when nobody will put the attempt aliased a, of the
// run aliased r, away: its runner has been silent since before $1, and either
// the run has ended or the lease ran out ($2) or was ended by a person. While
// the run goes on, a runner that comes back within the lease's two hours finds
// its work as it left it.
const abandonedAttempt = `a.ended_at IS NULL
	AND (r.runner_seen_at IS NULL OR r.runner_seen_at < $1)
	AND (r.state = 'ended' OR EXISTS (SELECT 1 FROM leases l WHERE l.id = a.lease_id
	                                    AND (l.released_at IS NOT NULL OR l.expires_at < $2)))`

// SweepRuns does the server's part when a runner is gone. It ends every run
// whose time is up, and parks every abandoned attempt (abandonedAttempt), one
// transaction each. It returns the number of attempts parked.
//
// Nobody can say what an abandoned agent spent since the last heartbeat, so its
// whole reservation is settled as spent, and what no heartbeat confirmed is
// noted as unconfirmed. The runner's meter has refused it
// money since well before this (WL-SPEC-86).
func (s *Store) SweepRuns(ctx context.Context, now time.Time) (parked int, err error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM runs WHERE live AND expires_at <= $1 ORDER BY id`, now)
	if err != nil {
		return 0, fmt.Errorf("find expired runs: %w", err)
	}
	expired, err := scanColumn[int64](rows, "find expired runs")
	if err != nil {
		return 0, err
	}
	for _, id := range expired {
		if err := s.expireRun(ctx, id); err != nil {
			return 0, err
		}
	}

	type abandoned struct{ run, attempt int64 }
	rows, err = s.db.QueryContext(ctx,
		`SELECT a.run_id, a.id FROM run_attempts a JOIN runs r ON r.id = a.run_id
		  WHERE `+abandonedAttempt+` ORDER BY a.id`, now.Add(-runnerSilence), now)
	if err != nil {
		return 0, fmt.Errorf("find abandoned attempts: %w", err)
	}
	found, err := collectRows(rows, "find abandoned attempts", func(r rowScanner) (abandoned, error) {
		var a abandoned
		err := r.Scan(&a.run, &a.attempt)
		return a, err
	})
	if err != nil {
		return 0, err
	}
	for _, f := range found {
		done := false
		err := s.recordRunEvent(ctx, "system", "run.attempt_ended", f.run, nil, func(tx *sql.Tx, eventID int64) error {
			run, err := lockRun(tx, f.run)
			if err != nil {
				return err
			}
			a, err := lockAttempt(tx, f.run, f.attempt)
			if err != nil {
				return err
			}
			// The runner may have come back since the list was read.
			var still bool
			if err := tx.QueryRow(
				`SELECT EXISTS (SELECT 1 FROM run_attempts a JOIN runs r ON r.id = a.run_id
				                 WHERE a.id = $3 AND `+abandonedAttempt+`)`,
				now.Add(-runnerSilence), now, f.attempt).Scan(&still); err != nil {
				return fmt.Errorf("recheck attempt %d: %w", f.attempt, err)
			}
			if !still {
				return errRunUnchanged
			}
			done = true
			return s.parkAbandoned(tx, now, run, a, eventID)
		})
		if err != nil {
			return parked, fmt.Errorf("park attempt %d: %w", f.attempt, err)
		}
		if done {
			parked++
		}
	}
	return parked, nil
}

func (s *Store) parkAbandoned(tx *sql.Tx, now time.Time, run *model.Run, a *runAttempt, eventID int64) error {
	// Before settling the agent, which locks its token.
	_, held, err := lockHeld(tx, a)
	if err != nil {
		return err
	}
	g, err := openAgent(tx, a.ID)
	if err != nil {
		return err
	}
	outcome, reason := model.AgentCrashed, model.ParkOutage
	if run.State == model.RunEnded {
		outcome, reason = model.AgentKilled, model.ParkStopped
	}
	if !held {
		reason = model.ParkTaken
	}
	if g != nil {
		if err := s.settleUnknown(tx, now, a, g, outcome, eventID); err != nil {
			return err
		}
	}
	was := *a
	a.State, a.ParkReason = model.AttemptParked, reason
	a.Note = "The runner has not been seen since " + seenAt(run) + ". Work it had not pushed is on its machine."
	if was.State == model.AttemptMerging {
		a.Note += " The pull request may still be in the merge queue."
		if err := takeOverOrder(tx, now, &was); err != nil {
			return err
		}
	}
	// What it pushed last may be there without a word on it (loadRunReasons).
	var why []string
	if was.NeedsPerson != nil {
		why = *was.NeedsPerson
	}
	a.NeedsPerson = new(runReasons(append([]string{"Its runner is gone, and may have pushed since."}, why...)))
	return s.saveAttempt(tx, now, &was, a, eventID)
}

// takeOverOrder makes the merge that a run has ordered one of Worklode's own, where
// the review gate is enforced: the loop then takes it back once the change is not
// approved, and nobody else would. Whether GitHub got the order is not known.
func takeOverOrder(tx *sql.Tx, now time.Time, a *runAttempt) error {
	l := GateLanding{Repo: a.Repo, Number: a.PRNumber, HeadSHA: a.HeadSHA}
	err := tx.QueryRow(`SELECT coalesce(pr.base_ref, '') FROM github_pull_requests pr
		  JOIN project_repos m ON m.repo = pr.repo JOIN projects p ON p.id = m.project_id
		 WHERE pr.repo = $1 AND pr.number = $2 AND pr.state = 'open' AND p.settings->>'review_gate' = 'enforce'`,
		l.Repo, l.Number).Scan(&l.BaseRef)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the order to merge %s: %w", l.key(), err)
	}
	return writeLanding(tx, now, l, "enqueue", "requested", "", &now)
}

func seenAt(r *model.Run) string {
	if r.RunnerSeenAt == nil {
		return "the start"
	}
	return r.RunnerSeenAt.UTC().Format("2006-01-02 15:04 UTC")
}
