package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/meter"
	"github.com/sunstoneinstitute/worklode/internal/runner/plan"
)

// runMetrics are the instruments of a process that drives runs (WL-REQ-32).
// They outlast each run. The zero value records nothing.
type runMetrics struct {
	meter  *meter.Metrics
	runner *runner.Metrics
	plan   *plan.Metrics
}

// tailnet holds the addresses that machines have in a tailnet.
var tailnet = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")}

// metricsAddress checks what --metrics-listen says. Whoever reaches the address
// can read the metrics, so it must not be a public one, nor a name, which may
// come to mean another address.
func metricsAddress(listen string) (netip.AddrPort, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("--metrics-listen must be an address and a port, like 127.0.0.1:9464, not %q", listen)
	}
	if host == "localhost" {
		host = "127.0.0.1"
	}
	at, err := netip.ParseAddrPort(net.JoinHostPort(host, port))
	if err != nil {
		return at, fmt.Errorf("--metrics-listen must be an address and a port, like 127.0.0.1:9464, not %q", listen)
	}
	ip := at.Addr().Unmap()
	if !ip.IsLoopback() && !slices.ContainsFunc(tailnet, func(p netip.Prefix) bool { return p.Contains(ip.WithZone("")) }) {
		return at, fmt.Errorf("--metrics-listen must be an address of this machine alone (127.0.0.1) or of its tailnet (100.64.0.0/10), not %s: anybody who reaches it can read the metrics", at.Addr())
	}
	return at, nil
}

// serveMetrics makes the instruments and serves them on listen until ctx ends.
// When the address cannot be had, it says so and goes on trying: no run waits
// for its metrics, and a tailnet may come up after the runner does.
func serveMetrics(ctx context.Context, listen netip.AddrPort, retry time.Duration, say func(string)) runMetrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	m := runMetrics{meter: meter.NewMetrics(reg), runner: runner.NewMetrics(reg), plan: plan.NewMetrics(reg)}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{
		ErrorHandling: promhttp.ContinueOnError,
		Registry:      reg,
		ErrorLog:      slog.NewLogLogger(slog.NewTextHandler(sayWriter(say), &slog.HandlerOptions{ReplaceAttr: noTime}), slog.LevelError),
	}))
	go func() {
		told := ""
		for ctx.Err() == nil {
			l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", listen.String())
			if err == nil {
				told = ""
				say("Metrics are at http://" + l.Addr().String() + "/metrics.")
				srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: time.Minute, IdleTimeout: 5 * time.Minute}
				stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
				err = srv.Serve(l)
				stop()
			}
			if ctx.Err() != nil {
				return
			}
			if err != nil && err.Error() != told {
				told = err.Error()
				say("Trouble: serve the metrics: " + told + ". It is tried again.")
			}
			select {
			case <-ctx.Done():
			case <-time.After(retry):
			}
		}
	}()
	return m
}
