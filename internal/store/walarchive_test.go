package store

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// TestWALArchiveMetricsReadTheArchiver covers a server that never archived:
// both times are 0, so an alert on their age or order can be written without
// a special case for a missing series.
func TestWALArchiveMetricsReadTheArchiver(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	st := OpenTestStore(t, WithWALArchiveMetrics(reg))
	var never bool
	if err := st.db.QueryRow(`SELECT last_archived_time IS NULL AND last_failed_time IS NULL FROM pg_stat_archiver`).Scan(&never); err != nil {
		t.Fatal(err)
	}
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if n := testutil.CollectAndCount(&walArchiveCollector{db: st.db.DB}); n != 2 || len(mfs) != 2 {
		t.Fatalf("collected %d series in %d families, want 2 in 2", n, len(mfs))
	}
	for _, mf := range mfs {
		if v := mf.GetMetric()[0].GetGauge().GetValue(); never && v != 0 {
			t.Errorf("%s = %v on a server that never archived, want 0", mf.GetName(), v)
		}
	}
}
