package store

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// countAborts gives s fresh metrics and returns a reader of how many
// transactions Postgres has aborted since. Tx hides an abort it could retry, so
// this is how a test sees two code paths taking their locks in opposite orders.
func countAborts(s *Store) func() float64 {
	s.metrics = newStoreMetrics(prometheus.NewRegistry())
	return func() (n float64) {
		for _, cause := range []string{"deadlock", "serialization"} {
			for _, outcome := range []string{"retried", "gave_up"} {
				n += testutil.ToFloat64(s.metrics.txAborts.WithLabelValues(cause, outcome))
			}
		}
		return n
	}
}

// TestTxRunsAnAbortedTransactionAgain: a transaction Postgres aborts runs again
// and commits once; one it refuses for any other reason does not run again, and
// one it keeps aborting ends with the error.
func TestTxRunsAnAbortedTransactionAgain(t *testing.T) {
	s := openTaskStore(t)
	raise := func(tx *sql.Tx, code string) error {
		_, err := tx.Exec(`DO $$ BEGIN RAISE EXCEPTION 'made up' USING ERRCODE = '` + code + `'; END $$`)
		return fmt.Errorf("wrapped: %w", err)
	}
	for _, tc := range []struct {
		name, code     string
		aborts         int // runs that fail before one succeeds
		runs, recorded int
		retried, gave  float64
	}{
		{"deadlock", "40P01", 2, 3, 1, 2, 0},
		{"serialization", "40001", 1, 2, 1, 1, 0},
		{"always aborted", "40P01", maxTxAttempts, maxTxAttempts, 0, maxTxAttempts - 1, 1},
		{"refused", "23505", 1, 1, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			countAborts(s)
			runs, ext := 0, nextExt(t)
			_, inserted, err := s.RecordEvent(t.Context(), "cli", ext, "abort", nil, func(tx *sql.Tx, _ int64) error {
				if runs++; runs <= tc.aborts {
					return raise(tx, tc.code)
				}
				return nil
			})
			if inserted != (tc.recorded == 1) || (err == nil) != inserted {
				t.Errorf("RecordEvent = %v, %v", inserted, err)
			}
			if !inserted && !pgViolation(err, tc.code, "") {
				t.Errorf("error %v lost its SQLSTATE", err)
			}
			var recorded int
			if err := s.db.QueryRow(`SELECT count(*) FROM events WHERE external_id = $1`, ext).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if runs != tc.runs || recorded != tc.recorded {
				t.Errorf("ran %d times and recorded %d events, want %d and %d", runs, recorded, tc.runs, tc.recorded)
			}
			cause := abortCause(&pgconn.PgError{Code: tc.code})
			if cause == "" {
				return
			}
			for outcome, want := range map[string]float64{"retried": tc.retried, "gave_up": tc.gave} {
				if got := testutil.ToFloat64(s.metrics.txAborts.WithLabelValues(cause, outcome)); got != want {
					t.Errorf("%s %s = %v, want %v", cause, outcome, got, want)
				}
			}
		})
	}

	t.Run("a canceled caller", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		runs := 0
		err := s.Tx(ctx, func(tx *sql.Tx) error {
			runs++
			err := raise(tx, "40P01")
			cancel()
			return err
		})
		if err == nil || runs > 1 {
			t.Errorf("ran %d times, %v; want one run and an error", runs, err)
		}
	})
}
