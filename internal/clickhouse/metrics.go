package clickhouse

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics instruments the ClickHouse reads (WL-REQ-32). A nil *Metrics records
// nothing.
type Metrics struct {
	queries  *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

// NewMetrics registers the ClickHouse instruments on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		queries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_clickhouse_queries_total",
			Help: "ClickHouse queries by reader and outcome: ok, error (ClickHouse did not answer), canceled (the caller went away) or rejected (the caller refused a row).",
		}, []string{"reader", "outcome"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "worklode_clickhouse_query_seconds",
			Help:    "ClickHouse query duration by reader, to the last row.",
			Buckets: []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30},
		}, []string{"reader"}),
	}
	reg.MustRegister(m.queries, m.duration)
	return m
}

func (m *Metrics) observe(reader, outcome string, d time.Duration) {
	if m == nil {
		return
	}
	m.queries.WithLabelValues(reader, outcome).Inc()
	m.duration.WithLabelValues(reader).Observe(d.Seconds())
}
