package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/derive"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/overview"
	"github.com/sunstoneinstitute/worklode/internal/skillsync"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

func TestObserveSkillSync(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	s.observeSkillSync(skillsync.Summary{Synced: 3, Changed: 1}, nil, 250*time.Millisecond)
	s.observeSkillSync(skillsync.Summary{Synced: 2, Deleted: 4}, errors.New("boom"), time.Second)

	for _, tc := range []struct {
		result string
		want   float64
	}{{"ok", 1}, {"error", 1}} {
		if got := testutil.ToFloat64(s.syncRuns.WithLabelValues(tc.result)); got != tc.want {
			t.Fatalf("syncRuns{%s} = %v, want %v", tc.result, got, tc.want)
		}
	}
	for _, tc := range []struct {
		action string
		want   float64
	}{{"synced", 5}, {"changed", 1}, {"deleted", 4}} {
		if got := testutil.ToFloat64(s.syncItems.WithLabelValues(tc.action)); got != tc.want {
			t.Fatalf("syncItems{%s} = %v, want %v", tc.action, got, tc.want)
		}
	}
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var count uint64
	for _, mf := range mfs {
		if mf.GetName() == "worklode_skill_sync_duration_seconds" {
			count = mf.GetMetric()[0].GetHistogram().GetSampleCount()
		}
	}
	if count != 2 {
		t.Fatalf("syncDuration observations = %d, want 2 (the error pass must be timed too)", count)
	}
}

func TestObserveAssignment(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	s.observeAssignment("assign")
	s.observeAssignment("assign")
	s.observeAssignment("unassign")
	s.observeAssignment("start")
	s.observeAssignment("stop")

	for _, tc := range []struct {
		action string
		want   float64
	}{{"assign", 2}, {"unassign", 1}, {"start", 1}, {"stop", 1}} {
		if got := testutil.ToFloat64(s.assignments.WithLabelValues(tc.action)); got != tc.want {
			t.Fatalf("assignments{%s} = %v, want %v", tc.action, got, tc.want)
		}
	}
}

// TestObserveAssignmentNilSafe checks a *server built without initMetrics
// (as tests in this package do) does not panic when a handler calls
// observeAssignment.
func TestObserveAssignmentNilSafe(t *testing.T) {
	t.Parallel()
	s := &server{}
	s.observeAssignment("assign")
}

func TestCockpitOutcome(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, "ok"},
		{"not found", store.ErrNotFound, "not_found"},
		{"wrapped not found", fmt.Errorf("get project: %w", store.ErrNotFound), "not_found"},
		{"other", errors.New("boom"), "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := cockpitOutcome(tt.err); got != tt.want {
				t.Fatalf("cockpitOutcome(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}

// TestObserveCockpitProjectionRegistersMetric asserts
// worklode_cockpit_projection_requests_total is registered (and, thanks to
// pre-initialisation, gatherable with zero observations) as soon as
// initMetrics runs.
func TestObserveCockpitProjectionRegistersMetric(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var found, foundRootCauseCalls bool
	for _, mf := range mfs {
		if mf.GetName() == "worklode_cockpit_projection_requests_total" {
			found = true
		}
		if mf.GetName() == "worklode_cockpit_rootcauses_calls" {
			foundRootCauseCalls = true
		}
	}
	if !found {
		t.Fatalf("worklode_cockpit_projection_requests_total not registered")
	}
	if !foundRootCauseCalls {
		t.Fatalf("worklode_cockpit_rootcauses_calls not registered")
	}
}

// TestObserveCockpitProjection covers the three outcomes across both
// surfaces, with no id label present anywhere.
func TestObserveCockpitProjection(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	s.observeCockpitProjection("api", nil)
	s.observeCockpitProjection("web", nil)
	s.observeCockpitProjection("api", store.ErrNotFound)
	s.observeCockpitProjection("web", errors.New("boom"))

	for _, tc := range []struct {
		surface, outcome string
		want             float64
	}{
		{"api", "ok", 1}, {"web", "ok", 1},
		{"api", "not_found", 1}, {"web", "not_found", 0},
		{"api", "error", 0}, {"web", "error", 1},
	} {
		if got := testutil.ToFloat64(s.cockpitProjections.WithLabelValues(tc.surface, tc.outcome)); got != tc.want {
			t.Fatalf("cockpitProjections{surface=%s,outcome=%s} = %v, want %v", tc.surface, tc.outcome, got, tc.want)
		}
	}
}

// TestObserveCockpitProjectionNilSafe checks a *server built without
// initMetrics (as tests in this package do) does not panic when a handler
// calls observeCockpitProjection.
func TestObserveCockpitProjectionNilSafe(t *testing.T) {
	t.Parallel()
	s := &server{}
	s.observeCockpitProjection("api", nil)
}

// TestObserveCockpitRootCauses covers the nil-safe recorder WL-840 added.
// cockpitRootCauseCalls is an unlabeled Histogram, so testutil.CollectAndCount
// (which counts collected metric series, always 1 here) can't distinguish one
// observation from many — the sample count has to be read off the gathered
// HistogramProto instead, as TestObserveSkillSync already does for
// syncDuration above.
func TestObserveCockpitRootCauses(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	s.observeCockpitRootCauses(42)
	s.observeCockpitRootCauses(7)

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var count uint64
	for _, mf := range mfs {
		if mf.GetName() == "worklode_cockpit_rootcauses_calls" {
			count = mf.GetMetric()[0].GetHistogram().GetSampleCount()
		}
	}
	if count != 2 {
		t.Fatalf("cockpitRootCauseCalls observation count = %d, want 2", count)
	}
}

// TestObserveCockpitRootCausesNilSafe checks a *server built without
// initMetrics (as tests in this package do) does not panic when a handler
// calls observeCockpitRootCauses.
func TestObserveCockpitRootCausesNilSafe(t *testing.T) {
	t.Parallel()
	s := &server{}
	s.observeCockpitRootCauses(42)
}

// TestObserveNavigation covers one successful route (home), one missing
// project section (project_section/not_found), and one asset response
// (asset/ok) — the three cases the plan calls out — plus registration and
// bounded labels with no project or task id anywhere.
func TestObserveNavigation(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	s.observeNavigation("home", "ok")
	s.observeNavigation("project_section", "not_found")
	s.observeNavigation("asset", "ok")

	for _, tc := range []struct {
		destination, outcome string
		want                 float64
	}{
		{"home", "ok", 1},
		{"project_section", "not_found", 1},
		{"asset", "ok", 1},
		{"home", "not_found", 0},
		{"projects", "ok", 0},
	} {
		if got := testutil.ToFloat64(s.navigations.WithLabelValues(tc.destination, tc.outcome)); got != tc.want {
			t.Fatalf("navigations{destination=%s,outcome=%s} = %v, want %v", tc.destination, tc.outcome, got, tc.want)
		}
	}

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var found bool
	for _, mf := range mfs {
		if mf.GetName() == "worklode_web_navigation_requests_total" {
			found = true
		}
	}
	if !found {
		t.Fatalf("worklode_web_navigation_requests_total not registered")
	}
}

// TestObserveNavigationNilSafe checks a *server built without initMetrics
// (as tests in this package do) does not panic when a handler calls
// observeNavigation.
func TestObserveNavigationNilSafe(t *testing.T) {
	t.Parallel()
	s := &server{}
	s.observeNavigation("home", "ok")
}

func TestObserveSPANilSafe(t *testing.T) {
	t.Parallel()
	s := &server{}
	s.observeSPA(spaPage)
}

func TestObserveSPA(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	s.observeSPA(spaPage)
	s.observeSPA(spaPage)
	s.observeSPA(spaAsset)
	s.observeSPA(spaAssetNotFound)

	for _, tc := range []struct {
		outcome string
		want    float64
	}{
		{spaPage, 2},
		{spaAsset, 1},
		{spaAssetNotFound, 1},
	} {
		if got := testutil.ToFloat64(s.spaRequests.WithLabelValues(tc.outcome)); got != tc.want {
			t.Fatalf("spaRequests{outcome=%s} = %v, want %v", tc.outcome, got, tc.want)
		}
	}
}

func TestObserveHomeRender(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	s.observeHomeRender(homeModeActor)
	s.observeHomeRender(homeModeActor)
	s.observeHomeRender(homeModeOpen)

	for _, tc := range []struct {
		mode string
		want float64
	}{
		{homeModeActor, 2},
		{homeModeOpen, 1},
		// Pre-initialised, so an instance nobody has landed empty on reads as
		// a flat zero rather than as no-data.
		{homeModeEmpty, 0},
	} {
		if got := testutil.ToFloat64(s.homeRenders.WithLabelValues(tc.mode)); got != tc.want {
			t.Fatalf("homeRenders{mode=%s} = %v, want %v", tc.mode, got, tc.want)
		}
	}

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var modes []string
	for _, mf := range mfs {
		if mf.GetName() != "worklode_web_home_renders_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				modes = append(modes, l.GetName()+"="+l.GetValue())
			}
		}
	}
	// The label is bounded to exactly the three modes: never a project id.
	want := []string{"mode=actor", "mode=empty", "mode=open"}
	slices.Sort(modes)
	if !slices.Equal(modes, want) {
		t.Fatalf("worklode_web_home_renders_total series = %v, want %v", modes, want)
	}
}

// TestObserveHomeRenderNilSafe checks a *server built without initMetrics
// (as tests in this package do) does not panic when homePage calls
// observeHomeRender.
func TestObserveHomeRenderNilSafe(t *testing.T) {
	t.Parallel()
	s := &server{}
	s.observeHomeRender(homeModeOpen)
}

func TestObserveInboxRender(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	s.observeInboxRender(inboxRenderRendered)
	s.observeInboxRender(inboxRenderRendered)
	s.observeInboxRender(inboxRenderEmpty)

	for _, tc := range []struct {
		outcome string
		want    float64
	}{
		{inboxRenderRendered, 2},
		{inboxRenderEmpty, 1},
	} {
		if got := testutil.ToFloat64(s.inboxRenders.WithLabelValues(tc.outcome)); got != tc.want {
			t.Fatalf("inboxRenders{outcome=%s} = %v, want %v", tc.outcome, got, tc.want)
		}
	}

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var outcomes []string
	for _, mf := range mfs {
		if mf.GetName() != "worklode_web_inbox_renders_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				outcomes = append(outcomes, l.GetName()+"="+l.GetValue())
			}
		}
	}
	// The label is bounded to exactly the two outcomes: never an actor or
	// task id.
	want := []string{"outcome=empty", "outcome=rendered"}
	slices.Sort(outcomes)
	if !slices.Equal(outcomes, want) {
		t.Fatalf("worklode_web_inbox_renders_total series = %v, want %v", outcomes, want)
	}
}

// TestObserveInboxRenderNilSafe checks a *server built without initMetrics
// does not panic when inboxPage calls observeInboxRender.
func TestObserveInboxRenderNilSafe(t *testing.T) {
	t.Parallel()
	s := &server{}
	s.observeInboxRender(inboxRenderEmpty)
}

func TestObserveAPISessionRequest(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	// Pre-initialised: every outcome is gatherable as a flat zero before any
	// request, rather than as no-data.
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var outcomes []string
	for _, mf := range mfs {
		if mf.GetName() != "worklode_api_session_requests_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			if v := m.GetCounter().GetValue(); v != 0 {
				t.Fatalf("pre-initialised series %v = %v, want 0", m.GetLabel(), v)
			}
			for _, l := range m.GetLabel() {
				outcomes = append(outcomes, l.GetName()+"="+l.GetValue())
			}
		}
	}
	// The label is bounded to exactly these outcomes: never an actor, route
	// or token.
	want := []string{
		"outcome=allowed", "outcome=forbidden", "outcome=refused_content_type",
		"outcome=refused_header", "outcome=refused_origin",
		"outcome=session_required", "outcome=unauthenticated",
	}
	slices.Sort(outcomes)
	if !slices.Equal(outcomes, want) {
		t.Fatalf("worklode_api_session_requests_total series = %v, want %v", outcomes, want)
	}

	counts := map[string]int{
		"allowed": 3, "unauthenticated": 2, "forbidden": 1, "session_required": 4,
		"refused_origin": 5, "refused_header": 6, "refused_content_type": 7,
	}
	for outcome, n := range counts {
		for range n {
			s.observeAPISessionRequest(outcome)
		}
	}
	for outcome, n := range counts {
		if got := testutil.ToFloat64(s.apiSessionRequests.WithLabelValues(outcome)); got != float64(n) {
			t.Fatalf("apiSessionRequests{outcome=%s} = %v, want %v", outcome, got, n)
		}
	}
}

// TestObserveAPISessionRequestNilSafe checks a *server built without
// initMetrics does not panic when apiGuard calls observeAPISessionRequest.
func TestObserveAPISessionRequestNilSafe(t *testing.T) {
	t.Parallel()
	s := &server{}
	s.observeAPISessionRequest("allowed")
}

func TestObserveListExpansion(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	s.observeListExpansion("docs", "body")
	s.observeListExpansion("docs", "body")

	if got := testutil.ToFloat64(s.listExpansions.WithLabelValues("docs", "body")); got != 2 {
		t.Errorf("listExpansions{docs,body} = %v, want 2", got)
	}

	// Nil-safe: a server built without initMetrics must not panic.
	(&server{}).observeListExpansion("docs", "body")
}

// The horizon gauge is what tells "the log is quiet" apart from "the commit
// horizon is stuck". It reads at scrape time, and a failed read must surface
// as a scrape error rather than as a plausible zero.
func TestEventHorizonCollector(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	reg.MustRegister(&eventHorizonCollector{
		position: func(context.Context) (store.EventLogPosition, error) {
			return store.EventLogPosition{Settled: 4711, Head: 4715}, nil
		},
	})

	const wantHead = `# HELP worklode_event_log_head_id Id of the newest committed event at scrape time. Above worklode_event_log_horizon_id, committed events wait for an open transaction that holds a lower id.
# TYPE worklode_event_log_head_id gauge
worklode_event_log_head_id 4715
`
	const wantHorizon = `# HELP worklode_event_log_horizon_id Event id that log readers can read up to at scrape time: no event at or below it can still appear. A log position, not a count. Absent while an open transaction holds an unknown id.
# TYPE worklode_event_log_horizon_id gauge
worklode_event_log_horizon_id 4711
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(wantHead+wantHorizon)); err != nil {
		t.Fatalf("gather: %v", err)
	}

	// A held log still reports its head, and leaves the horizon out.
	held := prometheus.NewRegistry()
	held.MustRegister(&eventHorizonCollector{
		position: func(context.Context) (store.EventLogPosition, error) {
			return store.EventLogPosition{Head: 4715}, store.ErrEventLogHeld
		},
	})
	if err := testutil.GatherAndCompare(held, strings.NewReader(wantHead)); err != nil {
		t.Fatalf("gather while held: %v", err)
	}

	failing := prometheus.NewRegistry()
	failing.MustRegister(&eventHorizonCollector{
		position: func(context.Context) (store.EventLogPosition, error) {
			return store.EventLogPosition{}, errors.New("horizon boom")
		},
	})
	if _, err := failing.Gather(); err == nil {
		t.Fatal("a failed horizon read gathered cleanly, want the scrape to error rather than report a stale zero")
	} else if !strings.Contains(err.Error(), "horizon boom") {
		t.Fatalf("gather error = %v, want it to name the underlying failure", err)
	}
}

// The collector is registered only when the server has a store, so the
// storeless *server the tests in this package build still initialises metrics.
func TestEventHorizonCollectorSkippedWithoutStore(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, mf := range mfs {
		if mf.GetName() == "worklode_event_log_horizon_id" {
			t.Fatal("worklode_event_log_horizon_id registered without a store to query")
		}
	}
}

func TestDBStatsCollector(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	reg.MustRegister(&dbStatsCollector{
		stats: func() sql.DBStats {
			return sql.DBStats{
				OpenConnections: 5,
				InUse:           3,
				Idle:            2,
				WaitCount:       7,
				WaitDuration:    2500 * time.Millisecond,
			}
		},
	})

	const want = `# HELP worklode_db_idle_connections Connections open but not in use.
# TYPE worklode_db_idle_connections gauge
worklode_db_idle_connections 2
# HELP worklode_db_in_use_connections Connections currently checked out of the pool.
# TYPE worklode_db_in_use_connections gauge
worklode_db_in_use_connections 3
# HELP worklode_db_open_connections Connections currently open in the pool (in use plus idle).
# TYPE worklode_db_open_connections gauge
worklode_db_open_connections 5
# HELP worklode_db_wait_count_total Total connection requests that had to wait because the pool was at its cap.
# TYPE worklode_db_wait_count_total counter
worklode_db_wait_count_total 7
# HELP worklode_db_wait_duration_seconds_total Total time spent waiting for a connection because the pool was at its cap.
# TYPE worklode_db_wait_duration_seconds_total counter
worklode_db_wait_duration_seconds_total 2.5
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want),
		"worklode_db_open_connections", "worklode_db_in_use_connections", "worklode_db_idle_connections",
		"worklode_db_wait_count_total", "worklode_db_wait_duration_seconds_total"); err != nil {
		t.Fatalf("gather: %v", err)
	}
}

// Registered alongside eventHorizonCollector, only when the server has a
// store — see TestEventHorizonCollectorSkippedWithoutStore.
func TestDBStatsCollectorSkippedWithoutStore(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, mf := range mfs {
		if mf.GetName() == "worklode_db_open_connections" {
			t.Fatal("worklode_db_open_connections registered without a store to query")
		}
	}
}

func TestRecordLocalMerge(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	// Every label is pre-initialised, so a reporter that has gone silent
	// reads as a flat zero rather than as no-data.
	for _, result := range []string{"advanced", "duplicate", "unknown_task"} {
		if got := testutil.ToFloat64(s.localMerges.WithLabelValues(result)); got != 0 {
			t.Fatalf("localMerges{%s} = %v before any report, want 0", result, got)
		}
	}

	s.recordLocalMerge(store.LocalMergeAdvanced)
	s.recordLocalMerge(store.LocalMergeDuplicate)
	s.recordLocalMerge(store.LocalMergeDuplicate)
	s.recordLocalMerge(store.LocalMergeUnknownTask)

	for _, tc := range []struct {
		result string
		want   float64
	}{{"advanced", 1}, {"duplicate", 2}, {"unknown_task", 1}} {
		if got := testutil.ToFloat64(s.localMerges.WithLabelValues(tc.result)); got != tc.want {
			t.Fatalf("localMerges{%s} = %v, want %v", tc.result, got, tc.want)
		}
	}
}

// TestRecordLocalMergeNilSafe: handlers call this on a server a test may have
// built without initMetrics.
func TestRecordLocalMergeNilSafe(t *testing.T) {
	t.Parallel()
	(&server{}).recordLocalMerge(store.LocalMergeAdvanced)
}

// TestObserveDeleteCounts: every entity/op/outcome combination is
// pre-initialised to zero (justification_required must be legible as a
// flat zero, not as no-data), and observeDelete increments the named one.
func TestObserveDeleteCounts(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	for _, entity := range deleteEntities {
		for _, op := range deleteOps {
			for _, outcome := range deleteOutcomes {
				if got := testutil.ToFloat64(s.deletes.WithLabelValues(entity, op, outcome)); got != 0 {
					t.Fatalf("deletes{%s,%s,%s} = %v before any request, want a pre-initialised 0",
						entity, op, outcome, got)
				}
			}
		}
	}

	s.observeDelete(entityTask, opDelete, deleteJustificationRequired)
	s.observeDelete(entityTask, opDelete, deleteOK)
	s.observeDelete(entityTask, opUndelete, deleteOK)
	s.observeDelete(entityDoc, opDelete, deleteNotFound)

	for _, tc := range []struct {
		entity, op, outcome string
		want                float64
	}{
		{entityTask, opDelete, deleteJustificationRequired, 1},
		{entityTask, opDelete, deleteOK, 1},
		{entityTask, opUndelete, deleteOK, 1},
		{entityDoc, opDelete, deleteNotFound, 1},
		{entityDoc, opUndelete, deleteOK, 0},
	} {
		got := testutil.ToFloat64(s.deletes.WithLabelValues(tc.entity, tc.op, tc.outcome))
		if got != tc.want {
			t.Fatalf("deletes{%s,%s,%s} = %v, want %v", tc.entity, tc.op, tc.outcome, got, tc.want)
		}
	}
}

// TestDeleteOutcomeClassifies: only a missing row is not_found; an
// already-deleted row (ErrInvalidInput) is an error, keeping the outcome
// set to the four values it names.
func TestDeleteOutcomeClassifies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"success", nil, deleteOK},
		{"missing row", fmt.Errorf("task WL-9: %w", store.ErrNotFound), deleteNotFound},
		{"already deleted", fmt.Errorf("already deleted: %w", store.ErrInvalidInput), deleteError},
		{"anything else", errors.New("boom"), deleteError},
	} {
		if got := deleteOutcome(tc.err); got != tc.want {
			t.Errorf("%s: deleteOutcome = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestObserveDeleteNilSafe: the handlers call it on a server a test may have
// built without initMetrics.
func TestObserveDeleteNilSafe(t *testing.T) {
	t.Parallel()
	(&server{}).observeDelete(entityTask, opDelete, deleteOK)
}

// TestRegisterRoutesLeavesNavMetricsUninitialised pins the position-independence
// the nav zero-series depend on (WL-186). The series are minted from the set of
// destinations registration collected, so they must be minted *after*
// registration finishes — from NewServer, not from inside registerRoutes, where
// a route added below the call would silently lose its zero-series.
func TestRegisterRoutesLeavesNavMetricsUninitialised(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	if _, err := s.registerRoutes(reg); err != nil {
		t.Fatalf("register routes: %v", err)
	}
	if len(s.navDestinations) == 0 {
		t.Fatal("registration collected no nav destinations")
	}
	if got := countNavSeries(t, reg); got != 0 {
		t.Fatalf("registerRoutes minted %d nav series; it must leave that to the caller, so a route registered anywhere in the function is covered", got)
	}

	s.initNavMetrics()
	unique := map[string]bool{}
	for _, d := range s.navDestinations {
		unique[d] = true
	}
	if got, want := countNavSeries(t, reg), len(unique)*4; got != want {
		t.Fatalf("nav series after initNavMetrics = %d, want %d (one per destination per outcome)", got, want)
	}
}

func countNavSeries(t *testing.T, g prometheus.Gatherer) int {
	t.Helper()
	mfs, err := g.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, mf := range mfs {
		if mf.GetName() == "worklode_web_navigation_requests_total" {
			return len(mf.GetMetric())
		}
	}
	return 0
}

func TestOverviewOutcome(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, "ok"},
		{"no graph", overview.ErrNoGraph, "no_graph"},
		{"wrapped no graph", fmt.Errorf("gap report: %w", overview.ErrNoGraph), "no_graph"},
		{"other", errors.New("boom"), "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := overviewOutcome(tt.err); got != tt.want {
				t.Fatalf("overviewOutcome(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}

// TestObserveOverviewRead: every read/outcome pair the handlers can produce
// is counted, and the pre-initialised series are there before the first
// request — except no_graph on the backbone-authoritative critical-path read, which
// cannot return ErrNoGraph and must not carry a permanently flat series.
func TestObserveOverviewRead(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	s.observeOverviewRead(readCriticalPath, overviewOutcome(nil))
	s.observeOverviewRead(readDrift, overviewOutcome(overview.ErrNoGraph))
	s.observeOverviewRead(readDrift, overviewOutcome(overview.ErrNoGraph))
	s.observeOverviewRead(readGaps, overviewOutcome(errors.New("sparql said no")))

	for _, tc := range []struct {
		read, outcome string
		want          float64
	}{
		{readCriticalPath, "ok", 1},
		{readDrift, "no_graph", 2},
		{readGaps, "error", 1},
		{readGaps, "ok", 0}, // pre-initialised, never observed
	} {
		got := testutil.ToFloat64(s.overviewReads.WithLabelValues(tc.read, tc.outcome))
		if got != tc.want {
			t.Errorf("overviewReads{%s,%s} = %v, want %v", tc.read, tc.outcome, got, tc.want)
		}
	}

	labels := gatheredLabelPairs(t, reg, "worklode_overview_reads_total", "read", "outcome")
	for _, read := range []string{readCriticalPath} {
		if slices.Contains(labels, read+"/"+overviewNoGraph) {
			t.Errorf("worklode_overview_reads_total has a %s/no_graph series; that read is backbone-authoritative and cannot return ErrNoGraph", read)
		}
	}
	for _, read := range []string{readDrift, readGaps} {
		if !slices.Contains(labels, read+"/"+overviewNoGraph) {
			t.Errorf("worklode_overview_reads_total is missing %s/no_graph; a graph-less instance must read as a flat count, not as no-data", read)
		}
	}
}

func TestDeriveOutcome(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		res  model.DeriveResult
		err  error
		want string
	}{
		{"written", model.DeriveResult{Bytes: 12}, nil, "written"},
		{"skipped", model.DeriveResult{Skipped: true}, nil, "skipped"},
		{"refused empty", model.DeriveResult{}, derive.ErrWouldEmptyGraph, "refused_empty"},
		{"wrapped refused empty", model.DeriveResult{},
			fmt.Errorf("observed/deploy: %w (the deriver produced no triples)", derive.ErrWouldEmptyGraph),
			"refused_empty"},
		{"error", model.DeriveResult{}, errors.New("PUT failed"), "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := deriveOutcome(tt.res, tt.err); got != tt.want {
				t.Fatalf("deriveOutcome(%+v, %v) = %q, want %q", tt.res, tt.err, got, tt.want)
			}
		})
	}
}

// TestObserveDeriveRun: one observation per deriver, and every source/outcome
// pair is pre-initialised so an instance nobody has run the derivers on reads
// as a flat zero rather than as no-data.
func TestObserveDeriveRun(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	s.observeDeriveRun(deriveDeploy, deriveOutcome(model.DeriveResult{Bytes: 40}, nil))
	s.observeDeriveRun(derivePRAffects, deriveOutcome(model.DeriveResult{Skipped: true}, nil))
	s.observeDeriveRun(derivePRAffects, deriveOutcome(model.DeriveResult{}, derive.ErrWouldEmptyGraph))

	for _, tc := range []struct {
		source, outcome string
		want            float64
	}{
		{deriveDeploy, "written", 1},
		{deriveDeploy, "error", 0}, // pre-initialised, never observed
		{derivePRAffects, "skipped", 1},
		{derivePRAffects, "refused_empty", 1},
	} {
		got := testutil.ToFloat64(s.deriveRuns.WithLabelValues(tc.source, tc.outcome))
		if got != tc.want {
			t.Errorf("deriveRuns{%s,%s} = %v, want %v", tc.source, tc.outcome, got, tc.want)
		}
	}

	labels := gatheredLabelPairs(t, reg, "worklode_derive_runs_total", "source", "outcome")
	if want := len(deriveSources) * len(deriveOutcomes); len(labels) != want {
		t.Fatalf("worklode_derive_runs_total has %d series (%v), want %d — every source/outcome pair pre-initialised",
			len(labels), labels, want)
	}
}

// TestObserveOverviewNilSafe checks a *server built without initMetrics (as
// tests in this package do) does not panic on either new instrument.
func TestObserveOverviewNilSafe(t *testing.T) {
	t.Parallel()
	s := &server{}
	s.observeOverviewRead(readDrift, overviewNoGraph)
	s.observeDeriveRun(deriveDeploy, deriveWritten)
}

func TestObserveMorningBriefRender(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	s.observeMorningBriefRender(morningBriefRenderRendered)
	s.observeMorningBriefRender(morningBriefRenderRendered)
	s.observeMorningBriefRender(morningBriefRenderEmpty)

	for _, tc := range []struct {
		outcome string
		want    float64
	}{
		{morningBriefRenderRendered, 2},
		{morningBriefRenderEmpty, 1},
		// Pre-initialised, so an outcome nobody has hit reads as a flat zero
		// rather than as no-data.
		{morningBriefRenderTruncated, 0},
	} {
		if got := testutil.ToFloat64(s.morningBriefRenders.WithLabelValues(tc.outcome)); got != tc.want {
			t.Fatalf("morningBriefRenders{outcome=%s} = %v, want %v", tc.outcome, got, tc.want)
		}
	}

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var outcomes []string
	for _, mf := range mfs {
		if mf.GetName() != "worklode_web_morning_brief_renders_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				outcomes = append(outcomes, l.GetName()+"="+l.GetValue())
			}
		}
	}
	// The label is bounded to exactly the three outcomes: never a project or
	// task id.
	want := []string{"outcome=empty", "outcome=rendered", "outcome=truncated"}
	slices.Sort(outcomes)
	if !slices.Equal(outcomes, want) {
		t.Fatalf("worklode_web_morning_brief_renders_total series = %v, want %v", outcomes, want)
	}
}

// TestObserveMorningBriefRenderNilSafe checks a *server built without
// initMetrics (as tests in this package do) does not panic when a handler
// calls observeMorningBriefRender.
func TestObserveMorningBriefRenderNilSafe(t *testing.T) {
	t.Parallel()
	s := &server{}
	s.observeMorningBriefRender(morningBriefRenderEmpty)
}

func TestObserveBriefReview(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)

	s.observeBriefReview(briefReviewAdvanced)
	s.observeBriefReview(briefReviewNoop)
	s.observeBriefReview(briefReviewNoop)

	for _, tc := range []struct {
		outcome string
		want    float64
	}{
		{briefReviewAdvanced, 1},
		{briefReviewNoop, 2},
		// Pre-initialised, so an outcome nobody has hit reads as a flat zero
		// rather than as no-data.
		{briefReviewInvalid, 0},
	} {
		if got := testutil.ToFloat64(s.briefReviews.WithLabelValues(tc.outcome)); got != tc.want {
			t.Fatalf("briefReviews{outcome=%s} = %v, want %v", tc.outcome, got, tc.want)
		}
	}

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var outcomes []string
	for _, mf := range mfs {
		if mf.GetName() != "worklode_web_brief_reviews_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				outcomes = append(outcomes, l.GetName()+"="+l.GetValue())
			}
		}
	}
	want := []string{"outcome=advanced", "outcome=invalid", "outcome=noop"}
	slices.Sort(outcomes)
	if !slices.Equal(outcomes, want) {
		t.Fatalf("worklode_web_brief_reviews_total series = %v, want %v", outcomes, want)
	}
}

// TestObserveBriefReviewNilSafe checks a *server built without initMetrics
// (as tests in this package do) does not panic when a handler calls
// observeBriefReview.
func TestObserveBriefReviewNilSafe(t *testing.T) {
	t.Parallel()
	s := &server{}
	s.observeBriefReview(briefReviewNoop)
}

// gatheredLabelPairs returns "<first value>/<second value>" for every series
// of a metric family, sorted. Looked up by label name rather than by
// position: Gather sorts label pairs alphabetically, which is not the order
// the CounterVec declares them in.
func gatheredLabelPairs(t *testing.T, reg *prometheus.Registry, name, first, second string) []string {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var out []string
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.GetMetric() {
			byName := map[string]string{}
			for _, lp := range m.GetLabel() {
				byName[lp.GetName()] = lp.GetValue()
			}
			out = append(out, byName[first]+"/"+byName[second])
		}
	}
	if len(out) == 0 {
		t.Fatalf("%s not registered", name)
	}
	slices.Sort(out)
	return out
}

// TestObserveRefsDerived: a node counts once by outcome, a rewrite counts as
// normalized, a run that wrote nothing counts nothing, and the series exist
// at zero (WL-REQ-1861).
func TestObserveRefsDerived(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)
	if got := testutil.CollectAndCount(s.refsDerived); got != 9 {
		t.Fatalf("refsDerived series = %d, want 9", got)
	}
	s.observeRefsDerived("rule", model.RefDeriveNode{Rewrites: 2}, true)
	s.observeRefsDerived("rule", model.RefDeriveNode{}, true)
	s.observeRefsDerived("rule", model.RefDeriveNode{Error: "x"}, true)
	s.observeRefsDerived("rule", model.RefDeriveNode{Rewrites: 1}, false)
	for outcome, want := range map[string]float64{"changed": 1, "unchanged": 1, "error": 1} {
		if got := testutil.ToFloat64(s.refsDerived.WithLabelValues("rule", outcome)); got != want {
			t.Errorf("refsDerived{rule,%s} = %v, want %v", outcome, got, want)
		}
	}
	if got := testutil.ToFloat64(s.refsNormalized.WithLabelValues("rule")); got != 1 {
		t.Errorf("refsNormalized{rule} = %v, want 1", got)
	}
	(&server{}).observeRefsDerived("task", model.RefDeriveNode{}, true) // nil-safe
}

func TestRetentionMetrics(t *testing.T) {
	t.Parallel()
	var nilM *retentionMetrics
	nilM.deleted(map[string]int64{"x": 1})
	nilM.failed()

	m := newRetentionMetrics(prometheus.NewRegistry(), []store.RetentionRule{{Pattern: "github:*", TTL: time.Hour}})
	m.deleted(map[string]int64{"github:*": 3})
	m.deleted(map[string]int64{"github:*": 2})
	m.failed()
	if got := testutil.ToFloat64(m.deletedTotal.WithLabelValues("github:*")); got != 5 {
		t.Fatalf("deleted{github:*} = %v, want 5", got)
	}
	if got := testutil.ToFloat64(m.errors); got != 1 {
		t.Fatalf("errors = %v, want 1", got)
	}
}
