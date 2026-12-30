package llm

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Outcomes of one prompt automation's question, the outcome label of
// worklode_automation_llm_calls_total (WL-REQ-159). The client records
// timeout, error and unconfigured. The executor records the rest, which depend
// on what the answer says, on the pass's budget, or on the cool-down after a
// call that got no answer.
const (
	CallMatch        = "match"
	CallNoMatch      = "no_match"
	CallChoice       = "choice"
	CallNoChoice     = "no_choice"
	CallTimeout      = "timeout"
	CallError        = "error"
	CallUnparseable  = "unparseable"
	CallUnconfigured = "unconfigured"
	CallBudget       = "budget"
	CallCooldown     = "cooldown"
)

// Metrics instruments the calls. A nil *Metrics records nothing.
type Metrics struct {
	calls    *prometheus.CounterVec
	duration prometheus.Histogram
}

// NewMetrics registers the instruments on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		calls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_automation_llm_calls_total",
			Help: "Questions prompt automations put to the language model, by outcome. unconfigured, budget and cooldown sent no request.",
		}, []string{"outcome"}),
		duration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "worklode_automation_llm_duration_seconds",
			Help:    "Duration of a prompt automation's language model request.",
			Buckets: []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30, 60},
		}),
	}
	reg.MustRegister(m.calls, m.duration)
	// So alert expressions see 0 rather than no data.
	for _, o := range []string{CallMatch, CallNoMatch, CallChoice, CallNoChoice, CallTimeout,
		CallError, CallUnparseable, CallUnconfigured, CallBudget, CallCooldown} {
		m.calls.WithLabelValues(o)
	}
	return m
}

// Call records the outcome of one question.
func (m *Metrics) Call(outcome string) {
	if m == nil {
		return
	}
	m.calls.WithLabelValues(outcome).Inc()
}

func (m *Metrics) observe(d time.Duration) {
	if m == nil {
		return
	}
	m.duration.Observe(d.Seconds())
}
