package review

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics holds the worklode_review_* instruments of WL-REQ-1327. A nil
// *Metrics records nothing. Every label is bounded by a CHECK or an enum:
// subject by reviews_subject_known, client by review_rounds_client_known,
// intent by review_threads_intent_known, verdict by
// review_rounds_verdict_known, reviewer_kind by the two values below.
type Metrics struct {
	rounds          *prometheus.CounterVec
	threads         *prometheus.CounterVec
	openThreads     *prometheus.GaugeVec
	questionLatency prometheus.Histogram
	timeToVerdict   prometheus.Histogram
	verdicts        *prometheus.CounterVec
	skimmed         *prometheus.CounterVec
	skimsRefused    *prometheus.CounterVec
	intentsClassed  *prometheus.CounterVec
	gateChanges     *prometheus.GaugeVec
	gateReviews     *prometheus.CounterVec
	statusPosts     *prometheus.CounterVec
	landings        *prometheus.CounterVec
	gateSyncs       *prometheus.CounterVec
	roundsRefused   *prometheus.CounterVec
}

var (
	subjects      = []string{"doc", "rule", "change"}
	clients       = []string{"crit", "web", "cli", "agent"}
	intents       = []string{"note", "change_request", "question"}
	verdicts      = []string{"approved", "changes_requested"}
	reviewerKinds = []string{"human", "agent"}
	skimDeciders  = []string{"author", "policy"}
	refusalRules  = []string{"non-mechanical", "no-diff", "document"}
	// intentOutcomes are how a crit thread's intent was set (WL-REQ-1885).
	intentOutcomes = []string{"jev", "default_unconfigured", "default_error"}

	// gateActions are what the review gate loop does to a review.
	gateActions = []string{"opened", "refreshed", "adopted", "closed", "error"}
	// statusOutcomes are the state posted, "held" for a success that GitHub's
	// own facts did not bear out and that went out as pending, and "error" when
	// GitHub did not take it.
	statusOutcomes = []string{"success", "pending", "failure", "held", "error"}
	// landingOps are what Worklode asks of GitHub for an approved pull request,
	// and cancel for taking it back.
	landingOps = []string{"merge", "enqueue", "auto_merge", "cancel"}
	// landingOutcomes: waiting is a pull request GitHub would not land yet, so
	// that nothing was asked, and held one whose task an unattended run took up at
	// the last moment.
	landingOutcomes = []string{"ok", "refused", "waiting", "held", "error"}
	// syncOutcomes: repaired is a pull request or a merge queue entry whose
	// delivery was lost, ok and error are one repository read.
	syncOutcomes = []string{"ok", "repaired", "error"}
	// roundRefusals are why a reviewer round was not stored.
	roundRefusals = []string{"heads", "reviewer", "files", "other"}
)

// NewMetrics registers the review instruments on reg and pre-initialises
// every bounded label combination, so a dashboard sees 0 rather than no data.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		rounds: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_review_rounds_total",
			Help: "Review rounds submitted, by review subject and client (WL-REQ-1327).",
		}, []string{"subject", "client"}),
		threads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_review_threads_total",
			Help: "Review threads opened, bare notes included, by intent (WL-REQ-1327).",
		}, []string{"intent"}),
		openThreads: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "worklode_review_open_threads",
			Help: "Open review threads, by subject, as counted after the last thread write (WL-REQ-1327).",
		}, []string{"subject"}),
		questionLatency: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "worklode_review_question_latency_seconds",
			Help:    "Seconds from a question thread's opening to the author's first reply (WL-REQ-1327).",
			Buckets: []float64{5, 15, 60, 300, 900, 3600},
		}),
		timeToVerdict: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "worklode_review_time_to_verdict_seconds",
			Help:    "Seconds from a review's opening to a reviewer round with a verdict (WL-REQ-1327).",
			Buckets: []float64{300, 1800, 7200, 86400, 604800},
		}),
		verdicts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_review_verdicts_total",
			Help: "Reviewer verdicts, by verdict and reviewer kind (WL-REQ-1327).",
		}, []string{"verdict", "reviewer_kind"}),
		skimmed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_review_skimmed_blocks_total",
			Help: "Skim spans stored in review guides, by who decided them (WL-REQ-1327).",
		}, []string{"decided_by"}),
		skimsRefused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_review_guide_skims_refused_total",
			Help: "Proposed skims the server refused, by the rule that fired (WL-REQ-1327).",
		}, []string{"rule"}),
		intentsClassed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_review_intent_classifications_total",
			Help: "Intents set by lode-server for crit threads, by outcome and intent (WL-REQ-1885).",
		}, []string{"outcome", "intent"}),
		gateChanges: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "worklode_review_gate_changes",
			Help: "Open changes in repositories with the review gate on, by gate state (WL-REQ-1777).",
		}, []string{"state"}),
		gateReviews: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_review_gate_reviews_total",
			Help: "What the review gate loop did to change reviews, by action (WL-REQ-1777).",
		}, []string{"action"}),
		statusPosts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_review_status_posts_total",
			Help: "Review statuses posted to GitHub, by outcome (WL-REQ-1777).",
		}, []string{"outcome"}),
		landings: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_review_landings_total",
			Help: "Landings of approved pull requests, by operation and outcome (WL-REQ-1777).",
		}, []string{"op", "outcome"}),
		gateSyncs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_review_gate_syncs_total",
			Help: "Reads of GitHub for deliveries that were lost, by outcome (WL-REQ-1777).",
		}, []string{"outcome"}),
		roundsRefused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "worklode_review_rounds_refused_total",
			Help: "Reviewer rounds that were refused, by reason (WL-REQ-1777).",
		}, []string{"reason"}),
	}
	reg.MustRegister(m.rounds, m.threads, m.openThreads, m.questionLatency, m.timeToVerdict, m.verdicts, m.skimmed, m.skimsRefused, m.intentsClassed,
		m.gateChanges, m.gateReviews, m.statusPosts, m.landings, m.gateSyncs, m.roundsRefused)
	for _, s := range GateStates {
		m.gateChanges.WithLabelValues(s)
	}
	for _, a := range gateActions {
		m.gateReviews.WithLabelValues(a)
	}
	for _, o := range statusOutcomes {
		m.statusPosts.WithLabelValues(o)
	}
	for _, op := range landingOps {
		for _, o := range landingOutcomes {
			m.landings.WithLabelValues(op, o)
		}
	}
	for _, o := range syncOutcomes {
		m.gateSyncs.WithLabelValues(o)
	}
	for _, o := range roundRefusals {
		m.roundsRefused.WithLabelValues(o)
	}
	for _, o := range intentOutcomes {
		for _, i := range intents {
			m.intentsClassed.WithLabelValues(o, i)
		}
	}
	for _, d := range skimDeciders {
		m.skimmed.WithLabelValues(d)
	}
	for _, r := range refusalRules {
		m.skimsRefused.WithLabelValues(r)
	}
	for _, s := range subjects {
		m.openThreads.WithLabelValues(s)
		for _, c := range clients {
			m.rounds.WithLabelValues(s, c)
		}
	}
	for _, i := range intents {
		m.threads.WithLabelValues(i)
	}
	for _, v := range verdicts {
		for _, k := range reviewerKinds {
			m.verdicts.WithLabelValues(v, k)
		}
	}
	return m
}

// Round counts one submitted round.
func (m *Metrics) Round(subject, client string) {
	if m == nil {
		return
	}
	m.rounds.WithLabelValues(subject, client).Inc()
}

// Thread counts one opened thread.
func (m *Metrics) Thread(intent string) {
	if m == nil {
		return
	}
	m.threads.WithLabelValues(intent).Inc()
}

// SetOpenThreads sets the open-thread gauge from a count per subject; a
// subject the map leaves out is 0.
func (m *Metrics) SetOpenThreads(counts map[string]int) {
	if m == nil {
		return
	}
	for _, s := range subjects {
		m.openThreads.WithLabelValues(s).Set(float64(counts[s]))
	}
}

// QuestionAnswered observes the time from a question to its first author reply.
func (m *Metrics) QuestionAnswered(latency time.Duration) {
	if m == nil {
		return
	}
	m.questionLatency.Observe(latency.Seconds())
}

// Verdict counts one reviewer verdict and observes the time since the review
// opened. actorKind is actors.kind; WL-REQ-1327 bounds the label to human and
// agent, so a service reviewer counts as agent.
func (m *Metrics) Verdict(verdict, actorKind string, sinceOpened time.Duration) {
	if m == nil {
		return
	}
	kind := "agent"
	if actorKind == "human" {
		kind = "human"
	}
	m.verdicts.WithLabelValues(verdict, kind).Inc()
	m.timeToVerdict.Observe(sinceOpened.Seconds())
}

// Skimmed counts one stored skim span; decidedBy is author or policy.
func (m *Metrics) Skimmed(decidedBy string) {
	if m == nil {
		return
	}
	m.skimmed.WithLabelValues(decidedBy).Inc()
}

// SkimRefused counts one refused skim; rule is one of refusalRules.
func (m *Metrics) SkimRefused(rule string) {
	if m == nil {
		return
	}
	m.skimsRefused.WithLabelValues(rule).Inc()
}

// IntentClassified counts one thread whose intent the server set; outcome is
// one of intentOutcomes.
func (m *Metrics) IntentClassified(outcome, intent string) {
	if m == nil {
		return
	}
	m.intentsClassed.WithLabelValues(outcome, intent).Inc()
}

// SetGateChanges sets the gauge of open changes from a count per gate state; a
// state the map leaves out is 0.
func (m *Metrics) SetGateChanges(counts map[string]int) {
	if m == nil {
		return
	}
	for _, s := range GateStates {
		m.gateChanges.WithLabelValues(s).Set(float64(counts[s]))
	}
}

// GateReview counts one thing the gate loop did to a review; action is one of
// gateActions.
func (m *Metrics) GateReview(action string) {
	if m == nil {
		return
	}
	m.gateReviews.WithLabelValues(action).Inc()
}

// StatusPost counts one review status; outcome is one of statusOutcomes.
func (m *Metrics) StatusPost(outcome string) {
	if m == nil {
		return
	}
	m.statusPosts.WithLabelValues(outcome).Inc()
}

// Landing counts one try to land a pull request; op is one of landingOps and
// outcome one of landingOutcomes.
func (m *Metrics) Landing(op, outcome string) {
	if m == nil {
		return
	}
	m.landings.WithLabelValues(op, outcome).Inc()
}

// GateSync counts one outcome of the search for lost deliveries, one of
// syncOutcomes.
func (m *Metrics) GateSync(outcome string) {
	if m == nil {
		return
	}
	m.gateSyncs.WithLabelValues(outcome).Inc()
}

// RoundRefused counts one reviewer round that was not stored; reason is one of
// roundRefusals.
func (m *Metrics) RoundRefused(reason string) {
	if m == nil {
		return
	}
	m.roundsRefused.WithLabelValues(reason).Inc()
}
