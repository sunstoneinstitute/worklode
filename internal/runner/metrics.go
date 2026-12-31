package runner

import (
	"context"
	"errors"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// What happened to a copy of unfinished work once its task had landed.
const (
	copyDeleted = "deleted" // everything in it is on the default branch
	copyKept    = "kept"    // it holds something else
)

const attemptLanded = "landed"

const (
	unseenKept     = "kept"     // it stayed off the pull request
	unseenDisarmed = "disarmed" // it was pushed before the yes, which was taken back
	unseenBack     = "put_back" // it was pushed before the yes, and taken off the pull request
	unseenArmed    = "armed"    // it was pushed before the yes, which still stands
)

const (
	resultOK    = "ok"
	resultError = "error"
)

var (
	actionKinds = []run.ActionKind{
		run.ActNext, run.ActLaunch, run.ActKill, run.ActSettle, run.ActPublish, run.ActRebase, run.ActRerun,
		run.ActRedeploy, run.ActMerge, run.ActUnqueue, run.ActState, run.ActPark, run.ActEnd,
	}
	agentPurposes = []model.AgentPurpose{model.AgentBuild, model.AgentResume, model.AgentRepair, model.AgentRebase}
	agentOutcomes = []model.AgentOutcome{
		model.AgentDone, model.AgentBlocked, model.AgentCrashed, model.AgentHung, model.AgentBroke, model.AgentKilled,
	}
	parkReasons = []model.ParkReason{
		model.ParkReview, model.ParkMergeOff, model.ParkChecks, model.ParkConflict, model.ParkCrashed, model.ParkUnsaved,
		model.ParkTaskBudget, model.ParkBudget, model.ParkBlocked, model.ParkClosed, model.ParkTaken, model.ParkDeploy,
		model.ParkStopped, model.ParkNoChange, model.ParkOutage, model.ParkWaits,
	}
)

// Metrics holds the runner's instruments (WL-REQ-32). A nil *Metrics records
// nothing. No label names a run, a task or an agent. What agents spend is with
// the meter.
type Metrics struct {
	passes   *prometheus.CounterVec // worklode_runner_passes_total{result}
	lastPass prometheus.Gauge       // worklode_runner_last_pass_timestamp_seconds
	actions  *prometheus.CounterVec // worklode_runner_actions_total{action,result}
	started  *prometheus.CounterVec // worklode_runner_agents_started_total{purpose}
	ended    *prometheus.CounterVec // worklode_runner_agents_ended_total{outcome}
	attempts *prometheus.CounterVec // worklode_runner_attempts_total{outcome}
	down     *prometheus.GaugeVec   // worklode_runner_service_down{service}
	sentBack prometheus.Counter     // worklode_runner_sent_back_total
	copies   *prometheus.CounterVec // worklode_runner_saved_copies_total{outcome}
	unseen   *prometheus.CounterVec // worklode_runner_unseen_changes_total{outcome}
}

// NewMetrics registers the runner's instruments on reg. One Metrics may serve
// one Runner after another.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	counters := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Name: "worklode_runner_" + name, Help: help}, labels)
	}
	m := &Metrics{
		passes: counters("passes_total",
			"Looks at everything by the unattended-run runner, by result (ok|error). error means that the server or the sandboxes could not be read, so nothing was decided.", "result"),
		lastPass: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "worklode_runner_last_pass_timestamp_seconds",
			Help: "When the runner last got through a look at everything. It stands still while no run is on.",
		}),
		actions: counters("actions_total",
			"What the rules asked the runner to do, by action and result (ok|error). An error is tried again.", "action", "result"),
		started: counters("agents_started_total", "Agents whose sandbox the runner started, by purpose.", "purpose"),
		ended:   counters("agents_ended_total", "Agents whose launch the runner settled, by outcome.", "outcome"),
		attempts: counters("attempts_total",
			"Tasks a run was done with, by outcome: landed, or why it left them to a person.", "outcome"),
		down: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "worklode_runner_service_down",
			Help: "Whether a service that the runner needs has stopped answering (1) or not (0), by service.",
		}, []string{"service"}),
		sentBack: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "worklode_runner_sent_back_total",
			Help: "Pull requests that a person had sent back and an agent was given the comments of.",
		}),
		copies: counters("saved_copies_total",
			"Copies of unfinished work that were looked at after their task had landed, by outcome (deleted|kept).", "outcome"),
		unseen: counters("unseen_changes_total",
			"Changes that needed a person who had already said yes to an older version, by outcome: kept off the pull request, or pushed before the yes, which was taken back (disarmed), or else the push was (put_back), or neither (armed).", "outcome"),
	}
	reg.MustRegister(m.passes, m.lastPass, m.actions, m.started, m.ended, m.attempts, m.down, m.sentBack, m.copies, m.unseen)
	// So that an alert sees a zero and not a gap.
	for _, result := range []string{resultOK, resultError} {
		m.passes.WithLabelValues(result)
		for _, k := range actionKinds {
			m.actions.WithLabelValues(string(k), result)
		}
	}
	for _, p := range agentPurposes {
		m.started.WithLabelValues(string(p))
	}
	for _, o := range agentOutcomes {
		m.ended.WithLabelValues(string(o))
	}
	m.attempts.WithLabelValues(attemptLanded)
	for _, p := range parkReasons {
		m.attempts.WithLabelValues(string(p))
	}
	for _, s := range []run.Service{run.ServiceGitHub, run.ServiceWorklode, run.ServiceModel} {
		m.down.WithLabelValues(string(s))
	}
	for _, o := range []string{copyDeleted, copyKept} {
		m.copies.WithLabelValues(o)
	}
	for _, o := range []string{unseenKept, unseenDisarmed, unseenBack, unseenArmed} {
		m.unseen.WithLabelValues(o)
	}
	return m
}

func okOr(ok bool) string {
	if ok {
		return resultOK
	}
	return resultError
}

// pass counts one look at everything. One that was cut off says nothing.
func (m *Metrics) pass(ctx context.Context, ok bool, now time.Time) {
	if m == nil || ctx.Err() != nil {
		return
	}
	m.passes.WithLabelValues(okOr(ok)).Inc()
	if ok {
		m.lastPass.Set(float64(now.UnixMilli()) / 1000)
	}
}

// action counts one thing the rules asked for.
func (m *Metrics) action(k run.ActionKind, err error) {
	if m == nil || errors.Is(err, context.Canceled) {
		return
	}
	m.actions.WithLabelValues(string(k), okOr(err == nil)).Inc()
}

func (m *Metrics) agentStarted(p model.AgentPurpose) {
	if m != nil {
		m.started.WithLabelValues(string(p)).Inc()
	}
}

func (m *Metrics) agentEnded(o model.AgentOutcome) {
	if m != nil {
		m.ended.WithLabelValues(string(o)).Inc()
	}
}

// attempt counts a task the run is done with. why is empty when it landed.
func (m *Metrics) attempt(why model.ParkReason) {
	if m == nil {
		return
	}
	if why == "" {
		why = attemptLanded
	}
	m.attempts.WithLabelValues(string(why)).Inc()
}

func (m *Metrics) service(s run.Service, down bool) {
	if m == nil {
		return
	}
	v := 0.0
	if down {
		v = 1
	}
	m.down.WithLabelValues(string(s)).Set(v)
}

// handedBack counts a pull request whose comments an agent was given.
func (m *Metrics) handedBack() {
	if m != nil {
		m.sentBack.Inc()
	}
}

// savedCopy counts one copy that was looked at after its task had landed.
func (m *Metrics) savedCopy(outcome string) {
	if m != nil {
		m.copies.WithLabelValues(outcome).Inc()
	}
}

// unseenCommits counts one change that a person's yes did not cover.
func (m *Metrics) unseenCommits(outcome string) {
	if m != nil {
		m.unseen.WithLabelValues(outcome).Inc()
	}
}
