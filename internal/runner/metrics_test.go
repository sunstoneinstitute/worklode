package runner_test

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// counted returns the runner's counters and gauges that are not zero, without
// the two that every pass moves.
func counted(t *testing.T, reg *prometheus.Registry) map[string]float64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, f := range families {
		for _, m := range f.GetMetric() {
			name := strings.TrimPrefix(f.GetName(), "worklode_runner_")
			for _, l := range m.GetLabel() {
				name += " " + l.GetValue()
			}
			if v := m.GetCounter().GetValue() + m.GetGauge().GetValue(); v != 0 && name != "passes_total ok" && name != "last_pass_timestamp_seconds" {
				got[name] = v
			}
		}
	}
	return got
}

// TestMetrics counts a night: one task lands after a crash and an outage of the
// server, and one is left to a person.
func TestMetrics(t *testing.T) {
	n := newNight(t, runnertest.Limits(), func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		switch {
		case spec.Task == "WL-2":
			s.Result = &runner.Result{Outcome: model.AgentBlocked, Note: "Which one?"}
		case spec.Agent.Purpose == model.AgentBuild:
			s.Result = nil
		}
		return s
	}, "WL-1", "WL-2")
	reg := prometheus.NewPedanticRegistry()
	n.cfg.Metrics = runner.NewMetrics(reg)
	n.minutes(2)
	n.away("server", true)
	n.minutes(4)
	got := counted(t, reg)
	if got["service_down worklode"] != 1 || got["passes_total error"] < 3 {
		t.Errorf("while the server is away: %v", got)
	}
	n.away("server", false)
	n.play2()
	got = counted(t, reg)
	for name, want := range map[string]float64{
		"agents_started_total build": 2, "agents_started_total resume": 1,
		"agents_ended_total crashed": 1, "agents_ended_total done": 1, "agents_ended_total blocked": 1,
		"attempts_total landed": 1, "attempts_total blocked": 1,
		"actions_total next ok": 2, "actions_total launch ok": 1, "actions_total publish ok": 1, "actions_total merge ok": 1,
		"actions_total park ok": 1, "actions_total end ok": 1, "service_down worklode": 0,
	} {
		if got[name] != want {
			t.Errorf("%s is %v, want %v", name, got[name], want)
		}
	}
	if t.Failed() {
		t.Logf("%v\n%s", got, n.story())
	}
	last, err := testutil.GatherAndCount(reg, "worklode_runner_last_pass_timestamp_seconds")
	if err != nil || last != 1 {
		t.Errorf("no time of the last pass: %d, %v", last, err)
	}
	if problems, err := testutil.GatherAndLint(reg); err != nil || len(problems) > 0 {
		t.Errorf("%v %v", problems, err)
	}
}
