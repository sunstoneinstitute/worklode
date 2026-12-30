package sandbox

import (
	"errors"
	"testing"
	"time"
)

// An agent that keeps its sandbox from being measured gains some minutes.
func TestFailedMeasurementsCount(t *testing.T) {
	now := time.Now()
	failed := errors.New("it took too long")
	w := &watched{measuring: true}
	for i, step := range []struct {
		used int64
		err  error
		over bool
		wait time.Duration
	}{
		{90, nil, false, measureEvery},
		{0, failed, false, measureAgain},
		{0, failed, false, measureAgain},
		{100, nil, false, measureEvery}, // the count begins again
		{0, failed, false, measureAgain},
		{0, failed, false, measureAgain},
		{0, failed, true, measureAgain},
		{101, nil, true, measureEvery},
	} {
		w.measuring = true
		if over := w.measured(step.used, step.err, 100, now); over != step.over || w.measuring || w.next != now.Add(step.wait) {
			t.Errorf("step %d: over = %v, %+v", i, over, w)
		}
	}
}
