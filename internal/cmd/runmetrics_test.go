package cmd

import (
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMetricsAddress lets nobody publish the metrics by accident.
func TestMetricsAddress(t *testing.T) {
	for listen, want := range map[string]string{
		"127.0.0.1:9464": "127.0.0.1:9464", "localhost:9464": "127.0.0.1:9464", "[::1]:9464": "[::1]:9464",
		"100.101.102.103:80": "100.101.102.103:80", "[fd7a:115c:a1e0::1]:80": "[fd7a:115c:a1e0::1]:80",
		":9464": "", "0.0.0.0:9464": "", "[::]:9464": "", "192.168.1.2:9464": "", "10.0.0.1:9464": "", "100.128.0.1:9464": "",
		"203.0.113.9:9464": "", "metrics.example:9464": "", "127.0.0.1": "", "9464": "", "[::ffff:203.0.113.9]:80": "", "127.0.0.1:http": "",
	} {
		at, err := metricsAddress(listen)
		if got := at.String(); (want == "") != (err != nil) || (want != "" && got != want) {
			t.Errorf("%q: %s, %v; want %q", listen, got, err, want)
		}
	}
	err := func() error {
		cmd := newRunServeCmd()
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetArgs([]string{"1", "--github-repo", "o/r", "--model", "m", "--author", "A <a@example.com>", "--metrics-listen", ":9464"})
		return cmd.ExecuteContext(t.Context())
	}()
	if err == nil || !strings.Contains(err.Error(), "--metrics-listen") {
		t.Errorf("a public address: %v", err)
	}
}

// TestMetricsAreServed looks at one address while one run follows the other,
// and takes the address as soon as it can be had.
func TestMetricsAreServed(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := taken.Addr().String()
	told := &serving{t: t}
	n, _, _, start := serviceBed(t)
	n.metrics = serveMetrics(t.Context(), netip.MustParseAddrPort(addr), 10*time.Millisecond, told.say)
	told.until("trouble", func() bool { return strings.Contains(told.story(), "Trouble: serve the metrics") })
	n.add(6, nil)
	n.add(7, nil)
	s := start("m")
	s.until("wait", func() bool { return strings.Contains(s.story(), "Waiting") })
	_ = taken.Close()
	told.until("metrics", func() bool { return strings.Contains(told.story(), "Metrics are at http://"+addr+"/metrics.") })
	s.leave(syscall.SIGTERM)

	resp, err := http.Get("http://" + addr + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`(?m)^worklode_runner_passes_total{result="ok"} ([2-9]|\d\d+)$`, `(?m)^worklode_runner_last_pass_timestamp_seconds [1-9]`,
		`(?m)^worklode_runner_service_down{service="worklode"} 0$`, `(?m)^worklode_meter_open_reservations 0$`,
		`(?m)^worklode_meter_calls_total{outcome="reported"} 0$`, `(?m)^go_goroutines `, `(?m)^promhttp_metric_handler_errors_total`,
	} {
		if !regexp.MustCompile(want).Match(body) {
			t.Errorf("the metrics lack %s", want)
		}
	}
	if strings.Count(told.story(), "Trouble") != 1 {
		t.Errorf("it says the same thing again and again:\n%s", told.story())
	}
	if resp, err := http.Get("http://" + addr + "/debug/pprof/"); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Errorf("something else is served there: %v", err)
	}
}
