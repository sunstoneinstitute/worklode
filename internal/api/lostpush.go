package api

import (
	"context"
	"errors"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/hooks"
)

// lostPushEvery is how often the server looks for merges whose push never came.
const lostPushEvery = time.Minute

// takeLostPushes lands the merges whose push never came, in every repository of a
// project. A failure is logged and the next tick retries.
func (s *server) takeLostPushes(ctx context.Context) {
	if err := hooks.TakeLostPushes(ctx, s.st, s.log, s.hookMetrics); err != nil && !errors.Is(err, context.Canceled) {
		s.log.Error("take lost pushes", "err", err)
	}
}
