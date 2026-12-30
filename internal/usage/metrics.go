package usage

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// The outcome label values.
const (
	outcomeOK      = "ok"
	outcomeError   = "error"
	outcomeSkipped = "skipped"
)

// The attribution label values.
const (
	attributedTask     = "task"
	attributedOverhead = "overhead"
	unattributed       = "unattributed"
)

// Metrics instruments the usage read (WL-REQ-32). A nil *Metrics records
// nothing.
type Metrics struct {
	runs        *prometheus.CounterVec
	lastSuccess prometheus.Gauge
	tokens      *prometheus.GaugeVec
	rows        prometheus.Counter
}

// NewMetrics registers the usage instruments on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		runs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_usage_sync_runs_total",
			Help: "Reads of token usage from ClickHouse, by outcome: ok, error, or skipped because another server was reading.",
		}, []string{"outcome"}),
		lastSuccess: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "worklode_usage_sync_last_success_timestamp_seconds",
			Help: "When the last usage read that completed started, on any server. 0 before the first one.",
		}),
		// A gauge, because every run reads its days again.
		tokens: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "worklode_usage_window_tokens",
			Help: "Tokens in the days the last completed usage read covered, by attribution: task, overhead (a project, no task) or unattributed (no lease and no mapped repository, not stored).",
		}, []string{"attribution"}),
		rows: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "worklode_usage_rows_written_total",
			Help: "Usage rows written. A read that finds nothing new writes none.",
		}),
	}
	reg.MustRegister(m.runs, m.lastSuccess, m.tokens, m.rows)
	for _, o := range []string{outcomeOK, outcomeError, outcomeSkipped} {
		m.runs.WithLabelValues(o)
	}
	m.window(nil)
	return m
}

func (m *Metrics) run(outcome string) {
	if m != nil {
		m.runs.WithLabelValues(outcome).Inc()
	}
}

func (m *Metrics) succeeded(at time.Time) {
	if m != nil && !at.IsZero() {
		m.lastSuccess.Set(float64(at.Unix()))
	}
}

func (m *Metrics) window(tokens map[string]int64) {
	if m == nil {
		return
	}
	for _, a := range []string{attributedTask, attributedOverhead, unattributed} {
		m.tokens.WithLabelValues(a).Set(float64(tokens[a]))
	}
}

func (m *Metrics) wrote(rows int) {
	if m != nil {
		m.rows.Add(float64(rows))
	}
}
