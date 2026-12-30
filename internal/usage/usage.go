// Package usage reads token usage from ClickHouse, where the agents' own
// telemetry lands, and stores what each agent session used on each UTC day
// (WL-REQ-279).
//
// A run reads whole days and replaces them, so reading a record twice, or
// reading one that arrived late, needs no bookkeeping. Days before the window
// are never written again: ClickHouse forgets its records after 30 days, and
// the stored history must outlive them.
package usage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/clickhouse"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// Interval is how often the server reads usage.
const Interval = 5 * time.Minute

const (
	day = 24 * time.Hour
	// lateDays is how many days before today every run reads again. An agent
	// that was offline sends its records late, and a lease can be registered
	// after the first of them.
	lateDays = 2
	// maxDays is how far a run reaches back: ClickHouse keeps 30 days, and
	// the oldest of them can be partly gone.
	maxDays = 29
)

// Syncer copies token usage from ClickHouse into the store.
type Syncer struct {
	Store      *store.Store
	ClickHouse *clickhouse.Client
	Metrics    *Metrics         // nil-safe
	Log        *slog.Logger     // nil = slog.Default()
	Now        func() time.Time // nil = time.Now
}

func (s *Syncer) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (s *Syncer) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Loop reads usage every interval until ctx is done, starting at once.
func (s *Syncer) Loop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := s.RunOnce(ctx); err != nil && ctx.Err() == nil {
			s.log().Warn("read token usage", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// RunOnce reads every day of the window once. When ClickHouse does not answer
// it stores nothing for the days it could not read, and the next run reaches
// back to the last one that succeeded.
func (s *Syncer) RunOnce(ctx context.Context) error {
	outcome, err := s.runOnce(ctx)
	if ctx.Err() == nil {
		s.Metrics.run(outcome)
	}
	return err
}

func (s *Syncer) runOnce(ctx context.Context) (string, error) {
	start := s.now()
	last, err := s.Store.LastUsageSync(ctx)
	if err != nil {
		return outcomeError, err
	}
	s.Metrics.succeeded(last)
	unlock, ok, err := s.Store.LockUsageSync(ctx)
	if err != nil {
		return outcomeError, err
	}
	if !ok {
		return outcomeSkipped, nil
	}
	defer unlock()

	projects, err := s.Store.ProjectsByRepo(ctx)
	if err != nil {
		return outcomeError, err
	}
	// Newest first, so that a day ClickHouse cannot serve holds up only the
	// days before it.
	tokens := map[string]int64{}
	var failed []error
	for d, from := window(start, last); !d.Before(from); d = d.Add(-day) {
		sessionErrs, err := s.syncDay(ctx, d, projects, tokens)
		if err != nil {
			return outcomeError, errors.Join(append(failed, err)...)
		}
		failed = append(failed, sessionErrs...)
	}
	if err := errors.Join(failed...); err != nil {
		return outcomeError, err
	}
	if err := s.Store.RecordUsageSync(ctx, start); err != nil {
		return outcomeError, err
	}
	s.Metrics.succeeded(start)
	s.Metrics.window(tokens)
	return outcomeOK, nil
}

// window returns the newest and the oldest day a run at now reads, when the
// last successful one was at last.
func window(now, last time.Time) (today, from time.Time) {
	today = now.Truncate(day)
	oldest := today.Add(-maxDays * day)
	if last.IsZero() {
		return today, oldest
	}
	from = last.Truncate(day)
	if from.After(today) {
		from = today
	}
	from = from.Add(-lateDays * day)
	if from.Before(oldest) {
		from = oldest
	}
	return today, from
}

// syncDay replaces the usage of d for every session ClickHouse has records of
// on that day, and adds the day's tokens to tokens by attribution. A session
// that cannot be stored is reported in sessionErrs and does not stop the rest.
func (s *Syncer) syncDay(ctx context.Context, d time.Time, projects map[string]string, tokens map[string]int64) (sessionErrs []error, err error) {
	recs, err := readRecords(ctx, s.ClickHouse, d)
	if err != nil {
		return nil, err
	}
	for _, reason := range slices.Sorted(maps.Keys(recs.ignored)) {
		s.log().Warn("token usage records ignored", "day", d.Format(time.DateOnly), "reason", reason, "records", recs.ignored[reason])
	}
	if len(recs.bySession) == 0 {
		return nil, nil
	}
	requests, err := readRequests(ctx, s.ClickHouse, d, slices.Sorted(maps.Keys(recs.services)))
	if err != nil {
		return nil, err
	}
	ids := slices.Sorted(maps.Keys(recs.bySession))
	windows, err := s.Store.SessionWindows(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		u := bill(d, id, recs.bySession[id], requests[id], windows[id], projects, tokens)
		if len(u.Tasks) == 0 && len(u.Overhead) == 0 {
			continue // nowhere to store it, so what is stored stays
		}
		n, err := s.Store.ReplaceSessionUsage(ctx, u)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			sessionErrs = append(sessionErrs, fmt.Errorf("store %s: %w", d.Format(time.DateOnly), err))
			continue
		}
		s.Metrics.wrote(n)
	}
	return sessionErrs, nil
}
