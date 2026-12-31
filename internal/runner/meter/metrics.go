package meter

import (
	"errors"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
)

// How a call that was let through came out.
const (
	callReported = "reported" // the provider told what it cost
	callFailed   = "failed"   // the provider said that it failed, which is free
	callUnsent   = "unsent"   // nothing of it left
	callUnseen   = "unseen"   // its end was not seen, so it counts at its bound
	callUnpriced = "unpriced" // its report was not to be understood or above the bound, and the launch is stopped
)

var callOutcomes = []string{callReported, callFailed, callUnsent, callUnseen, callUnpriced}

// Why the meter did not let something through.
const (
	refusedShort       = "out_of_money"
	refusedBusy        = "busy"    // too many calls at once, or they hold the money
	refusedStopped     = "stopped" // the launch may not spend any more
	refusedClosed      = "ended"   // the launch has ended
	refusedPaused      = "paused"
	refusedJournal     = "journal" // the journal cannot be written
	refusedTooLarge    = "too_large"
	refusedJSON        = "bad_json"
	refusedRule        = "not_allowed"  // something in the request that the meter does not allow
	refusedNoPrice     = "no_price"     // a model without a price
	refusedNoCount     = "no_count"     // the provider did not count the tokens
	refusedKey         = "bad_key"      // not the launch's key
	refusedPath        = "unknown_path" // neither a model call nor a tunnel
	refusedHost        = "host"         // a tunnel to a host or port that is not allowed
	refusedHello       = "tls_hello"    // a tunnel without the right server name in it
	refusedUnreachable = "unreachable"  // a tunnel to an allowed host with a bad address or none
	refusedPackage     = "package"      // a package that no lock file names, or a tunnel to a registry
	refusedOther       = "other"
)

var refusalReasons = []string{
	refusedShort, refusedBusy, refusedStopped, refusedClosed, refusedPaused, refusedJournal, refusedTooLarge, refusedJSON,
	refusedRule, refusedNoPrice, refusedNoCount, refusedKey, refusedPath, refusedHost, refusedHello, refusedUnreachable,
	refusedPackage, refusedOther,
}

// Metrics holds the meter's instruments (WL-REQ-32). A nil *Metrics records
// nothing, so a meter runs without them. No label names an agent or a model.
type Metrics struct {
	calls    *prometheus.CounterVec // worklode_meter_calls_total{outcome}
	charged  prometheus.Counter     // worklode_meter_charged_micros_total
	refusals *prometheus.CounterVec // worklode_meter_refusals_total{reason}
	packages *prometheus.CounterVec // worklode_meter_packages_total{registry,outcome}
	// meter is the one whose launches the gauges show, the latest that got
	// these metrics.
	meter atomic.Pointer[Meter]
}

// NewMetrics registers the meter's instruments on reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		calls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_meter_calls_total",
			Help: "Model calls the meter let through, by outcome (reported|failed|unsent|unseen|unpriced). unseen counts at the most the call could cost, and unpriced stops the launch.",
		}, []string{"outcome"}),
		charged: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "worklode_meter_charged_micros_total",
			Help: "Money charged to launches for their model calls, in millionths of a USD. Calls that a crash of the runner cut off are missing.",
		}),
		refusals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_meter_refusals_total",
			Help: "Requests of agents that the meter did not let through, by reason.",
		}, []string{"reason"}),
		packages: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_meter_packages_total",
			Help: "Files that lock files name and agents asked for, by registry (go|npm|pypi) and outcome (cached|fetched|mismatch|failed). mismatch means that the registry sent something else than the lock file names.",
		}, []string{"registry", "outcome"}),
	}
	reg.MustRegister(m.calls, m.charged, m.refusals, m.packages,
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "worklode_meter_open_reservations",
			Help: "Launches that have a reservation and have not ended.",
		}, func() float64 { n, _ := m.meter.Load().openReservations(); return float64(n) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "worklode_meter_open_reservations_micros",
			Help: "What the open reservations still allow to be spent, in millionths of a USD. Calls under way are part of it.",
		}, func() float64 { _, left := m.meter.Load().openReservations(); return inMicros(left) }),
	)
	// So that an alert sees a zero and not a gap.
	for _, outcome := range callOutcomes {
		m.calls.WithLabelValues(outcome)
	}
	for _, reason := range refusalReasons {
		m.refusals.WithLabelValues(reason)
	}
	for _, registry := range []string{"go", "npm", "pypi"} {
		for _, outcome := range packageOutcomes {
			m.packages.WithLabelValues(registry, outcome)
		}
	}
	return m
}

// watch makes the gauges show a meter's launches.
func (m *Metrics) watch(meter *Meter) {
	if m != nil {
		m.meter.Store(meter)
	}
}

// call counts one call that was let through, when it is settled.
func (m *Metrics) call(outcome string, cost pico) {
	if m == nil {
		return
	}
	m.calls.WithLabelValues(outcome).Inc()
	m.charged.Add(inMicros(cost))
}

// refused counts one request that was not let through.
func (m *Metrics) refused(reason string) {
	if m == nil {
		return
	}
	m.refusals.WithLabelValues(reason).Inc()
}

// packaged counts one file that a lock file names.
func (m *Metrics) packaged(registry, outcome string) {
	if m == nil {
		return
	}
	m.packages.WithLabelValues(registry, outcome).Inc()
}

// openReservations is how many launches have not ended, and what they may still
// spend.
func (m *Meter) openReservations() (launches int, left pico) {
	if m == nil {
		return 0, 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.accounts {
		a.mu.Lock()
		if !a.closed {
			launches++
			left = left.plus(max(0, a.reserved-a.settled))
		}
		a.mu.Unlock()
	}
	return launches, left
}

// inMicros does not round, unlike pico.micros: many small calls add up here.
func inMicros(p pico) float64 { return float64(p) / picoPerMicro }

// reasonFor is the label for an error that a call was refused with. failFor
// makes the agent's answer from the same errors.
func reasonFor(err error) string {
	var no refused
	switch {
	case errors.Is(err, errShort):
		return refusedShort
	case errors.Is(err, errStopped):
		return refusedStopped
	case errors.Is(err, errClosed):
		return refusedClosed
	case errors.Is(err, errPaused):
		return refusedPaused
	case errors.Is(err, errBusy):
		return refusedBusy
	case errors.Is(err, errJournal):
		return refusedJournal
	case errors.Is(err, errNoCount):
		return refusedNoCount
	case errors.Is(err, errTooLarge):
		return refusedTooLarge
	case errors.Is(err, errJSON):
		return refusedJSON
	case errors.As(err, &no):
		if no.noPrice {
			return refusedNoPrice
		}
		return refusedRule
	}
	return refusedOther
}
