package api_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/clickhouse/clickhousetest"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// A server with a ClickHouse reads token usage in the background, and one
// without never starts.
func TestServerReadsUsageFromClickHouse(t *testing.T) {
	t.Parallel()
	metrics := func(admin http.Handler) string {
		return doReq(t, admin, "GET", "/metrics", "", nil).Body.String()
	}
	_, admin, err := api.NewServer(store.OpenTestStore(t), api.Config{BackgroundCtx: t.Context(), Metrics: prometheus.NewRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(metrics(admin), "worklode_usage_") {
		t.Error("a server without ClickHouse registers usage metrics")
	}

	st, ch := store.OpenTestStore(t), clickhousetest.New(t)
	createProject(t, st, "proj")
	if err := st.AddRepo(t.Context(), "proj", "acme/proj"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	ch.InsertMetrics(clickhousetest.Metric{Start: now.Add(-time.Minute), At: now, Value: 1000, Attrs: map[string]string{
		"session.id": "s1", "type": "output", "model": "claude-sonnet-5", "vcs.owner.name": "acme", "vcs.repository.name": "proj"}})
	_, admin, err = api.NewServer(st, api.Config{BackgroundCtx: t.Context(), ClickHouseDSN: ch.DSN(), Metrics: prometheus.NewRegistry()})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); !strings.Contains(metrics(admin), `worklode_usage_sync_runs_total{outcome="ok"} 1`); {
		if time.Now().After(deadline) {
			t.Fatalf("no completed usage read:\n%s", metrics(admin))
		}
		time.Sleep(20 * time.Millisecond)
	}
	cost, err := st.ProjectCost(t.Context(), "proj", time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cost.Totals) != 1 || cost.Totals[0].OverheadTokens.Output != 1000 {
		t.Errorf("project cost = %+v, want 1000 output tokens of overhead", cost.Totals)
	}
	if want := `worklode_clickhouse_queries_total{outcome="ok",reader="usage"}`; !strings.Contains(metrics(admin), want) {
		t.Errorf("metrics lack %s", want)
	}
}
