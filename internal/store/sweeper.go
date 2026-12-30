package store

import (
	"context"
	"log/slog"
	"time"
)

// leaseSweepInterval is how often a serving store expires stale leases. Well
// under the shortest lease TTL, so a reclaimed task is back in ready within
// about a minute of its holder going quiet.
const leaseSweepInterval = 60 * time.Second

// StartLeaseSweeper runs ExpireLeases on a background goroutine every
// leaseSweepInterval until ctx is cancelled. The loop and its
// worklode_lease_sweeper_runs_total counter live here rather than in the
// serve command because the sweep is this package's operation (WL-REQ-32).
// Callers get the counter by opening the store WithMetrics.
func (s *Store) StartLeaseSweeper(ctx context.Context) {
	go s.sweepLeases(ctx, leaseSweepInterval)
}

// sweepLeases is StartLeaseSweeper's loop, with the interval as a parameter so
// tests need not wait a minute for a tick. A sweep that fails because ctx was
// cancelled (shutdown) ends the loop and records nothing — neither ok nor
// error — so shutdown does not spike the error rate; every other outcome is
// counted and the loop continues.
//
// Whether a failure was shutdown is decided by the context, not by the shape
// of the error. Cancelling mid-round-trip tears the pooled connection down
// under the driver, which surfaces whatever the aborted syscall returned
// ("write tcp ...: i/o timeout", "database is closed") rather than a wrapped
// context.Canceled — so matching on the error alone would count shutdown as a
// failed sweep.
//
// Each tick also puts away what an unattended run left behind when its runner
// is gone (SweepRuns, runsweep.go), and runs the finished-plan settle
// (SettleFinishedPlans, planlifecycle.go) and the WL-REQ-1235 task-activity purge (PurgeTaskActivity, activity.go), after
// the lease sweep, on this same goroutine and ticker rather than a second
// one each — they are independent operations the tick performs, not a
// continuation of the lease sweep, so a lease-sweep failure does not skip
// them.
func (s *Store) sweepLeases(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n, err := s.ExpireLeases(ctx, s.nowFn().UTC())
			if err != nil && ctx.Err() != nil {
				return
			}
			s.metrics.sweeperRun(err)
			switch {
			case err != nil:
				slog.Error("expire leases", "err", err)
			case n > 0:
				slog.Info("expired leases", "count", n)
			}

			parked, sweepErr := s.SweepRuns(ctx, s.nowFn().UTC())
			if sweepErr != nil && ctx.Err() != nil {
				return
			}
			s.metrics.runOp("sweep", sweepErr)
			switch {
			case sweepErr != nil:
				slog.Error("sweep unattended runs", "err", sweepErr)
			case parked > 0:
				slog.Warn("parked the work of a run whose runner is gone", "count", parked)
			}

			executed, executeErr := s.SettleFinishedPlans(ctx)
			if executeErr != nil && ctx.Err() != nil {
				return
			}
			switch {
			case executeErr != nil:
				slog.Error("settle finished plans", "err", executeErr)
			case executed > 0:
				slog.Info("executed finished plans", "count", executed)
			}

			purged, purgeErr := s.PurgeTaskActivity(ctx, s.nowFn().UTC())
			if purgeErr != nil && ctx.Err() != nil {
				return
			}
			s.metrics.activityPurgeRun(purgeErr)
			switch {
			case purgeErr != nil:
				slog.Error("purge task activity", "err", purgeErr)
			case purged > 0:
				slog.Info("purged task activity", "count", purged)
			}
		}
	}
}
