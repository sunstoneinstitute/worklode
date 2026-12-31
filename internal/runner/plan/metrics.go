package plan

import (
	"github.com/prometheus/client_golang/prometheus"
)

// How a start of Claude Code came out.
const (
	startDone    = "done"         // the agent had nothing more to say
	startCut     = "cut"          // the runner ended it
	startBroke   = "out_of_money" // the task's money was used up
	startStopped = "stopped"      // its use could not be counted
	startLimited = "limited"      // a limit of the plan was reached
	startDown    = "down"         // the model could not be reached
	startRefused = "refused"      // a person has to do something first
	startFailed  = "failed"       // it broke
)

var allStarts = []string{startDone, startCut, startBroke, startStopped, startLimited, startDown, startRefused, startFailed}

// The provider's names of the plan's limits, as labels.
var windows = map[string]string{"five_hour": "5h", "seven_day": "week", "seven_day_opus": "week_model", "seven_day_sonnet": "week_model"}

// Metrics holds the instruments of a plan's night (WL-REQ-32). A nil *Metrics
// records nothing. No label names an agent or a model.
type Metrics struct {
	starts  *prometheus.CounterVec // worklode_plan_starts_total{outcome}
	answers prometheus.Counter     // worklode_plan_answers_total
	listed  prometheus.Counter     // worklode_plan_list_price_micros_total
	away    prometheus.Gauge       // worklode_plan_waiting
	used    *prometheus.GaugeVec   // worklode_plan_used_ratio{window}
}

// NewMetrics registers the instruments on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		starts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_plan_starts_total",
			Help: "Starts of Claude Code on the owner's plan, by how they came out (done|cut|out_of_money|stopped|limited|down|refused|failed).",
		}, []string{"outcome"}),
		answers: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "worklode_plan_answers_total",
			Help: "Answers of the model to agents on the owner's plan.",
		}),
		listed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "worklode_plan_list_price_micros_total",
			Help: "What those answers would cost at list price, in millionths of a USD. Nothing of it is billed.",
		}),
		away: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "worklode_plan_waiting",
			Help: "1 while no agent on the owner's plan may use the model, because a limit is reached or it does not answer.",
		}),
		used: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "worklode_plan_used_ratio",
			Help: "How much of a limit of the owner's plan is used, as the provider last said, by window (5h|week|week_model).",
		}, []string{"window"}),
	}
	reg.MustRegister(m.starts, m.answers, m.listed, m.away, m.used)
	// So that an alert sees a zero and not a gap.
	for _, outcome := range allStarts {
		m.starts.WithLabelValues(outcome)
	}
	return m
}

func (m *Metrics) start(outcome string) {
	if m != nil {
		m.starts.WithLabelValues(outcome).Inc()
	}
}

func (m *Metrics) answer(micros int64) {
	if m != nil {
		m.answers.Inc()
		m.listed.Add(float64(micros))
	}
}

func (m *Metrics) waiting(yes bool) {
	if m == nil {
		return
	}
	m.away.Set(0)
	if yes {
		m.away.Set(1)
	}
}

func (m *Metrics) plan(l *limitInfo) {
	if m == nil {
		return
	}
	if w := windows[l.Kind]; w != "" && l.Utilization > 0 {
		m.used.WithLabelValues(w).Set(l.Utilization)
	}
	for name, of := range l.Windows {
		if w := windows[name]; w != "" {
			m.used.WithLabelValues(w).Set(of.Utilization)
		}
	}
}
