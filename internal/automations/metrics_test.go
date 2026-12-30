package automations

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestMetricsPass(t *testing.T) {
	var none *Metrics
	none.Pass(PassFired)

	m := NewMetrics(prometheus.NewRegistry())
	if n := testutil.CollectAndCount(m.passes); n != 6 {
		t.Fatalf("%d series before any pass, want the 6 outcomes at zero", n)
	}
	m.Pass(PassFired)
	m.Pass(PassFired)
	m.Pass(PassStale)
	for o, want := range map[string]float64{PassFired: 2, PassStale: 1, PassNoMatch: 0} {
		if got := testutil.ToFloat64(m.passes.WithLabelValues(o)); got != want {
			t.Errorf("passes{%s} = %v, want %v", o, got, want)
		}
	}
}
