package automations

import "github.com/prometheus/client_golang/prometheus"

// Outcomes of one pass, the outcome label of worklode_automation_passes_total
// (WL-REQ-159).
const (
	PassFired   = "fired"
	PassNoMatch = "no_match"
	PassStale   = "stale"
	PassRefused = "refused"
	PassSkipped = "skipped"
	PassError   = "error"
)

// Metrics counts evaluation passes. A nil *Metrics records nothing.
type Metrics struct {
	passes *prometheus.CounterVec
}

// NewMetrics registers the pass counter on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		passes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_automation_passes_total",
			Help: "Workflow automation passes, one per task transition, by outcome: fired, no_match, stale, refused, skipped or error.",
		}, []string{"outcome"}),
	}
	reg.MustRegister(m.passes)
	// So alert expressions see 0 rather than no data.
	for _, o := range []string{PassFired, PassNoMatch, PassStale, PassRefused, PassSkipped, PassError} {
		m.passes.WithLabelValues(o)
	}
	return m
}

// Pass records the outcome of one pass.
func (m *Metrics) Pass(outcome string) {
	if m == nil {
		return
	}
	m.passes.WithLabelValues(outcome).Inc()
}
