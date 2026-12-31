package meter

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// meterMetrics returns metrics and a function that tells which counters of
// calls and refusals went up since it was called last.
func meterMetrics() (*Metrics, *prometheus.Registry, func() string) {
	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	before := map[string]float64{}
	return m, reg, func() string {
		var up []string
		look := func(kind string, vec *prometheus.CounterVec, labels []string) {
			for _, l := range labels {
				now := testutil.ToFloat64(vec.WithLabelValues(l))
				if n := now - before[kind+l]; n > 0 {
					up = append(up, fmt.Sprintf("%s %s %v", kind, l, n))
				}
				before[kind+l] = now
			}
		}
		look("call", m.calls, callOutcomes)
		look("refused", m.refusals, refusalReasons)
		return strings.Join(up, ", ")
	}
}

// TestMetrics goes through every way in which a request can end.
func TestMetrics(t *testing.T) {
	metrics, reg, up := meterMetrics()
	n := newNetwork(t)
	b := newBed(t, func(c *Config) {
		hostsFor(map[int64][]string{1: {"git.example.com", "private.example.com"}})(c)
		c.Metrics, c.Listen = metrics, "127.0.0.1:0"
	}, n.use)
	key := b.open(1, 100_000_000)
	seen := map[string]bool{}
	want := func(what, counters string) {
		t.Helper()
		got := up()
		if got != counters {
			t.Errorf("%s: counted as %q, want %q", what, got, counters)
		}
		for _, c := range strings.Split(got, ", ") {
			name, _, _ := strings.Cut(strings.Replace(c, " ", "/", 1), " ")
			seen[name] = true
		}
	}
	answerWith := func(usage string) {
		b.fake.setAnswer(func(f *fakeProvider, w http.ResponseWriter, _ *http.Request, body []byte) { f.reply(w, body, usage) })
	}

	answerWith(`{"input_tokens":10,"output_tokens":5}`)
	b.want(b.call(1, key, hello), 200, "message")
	b.want(b.call(1, key, helloStream), 200, "")
	want("two calls", "call reported 2")
	cost := 2 * pico(10*4_000_003+5*20_000_023)
	if got := testutil.ToFloat64(metrics.charged); got != inMicros(cost) {
		t.Errorf("charged %v micros, want %v", got, inMicros(cost))
	}
	b.fake.setAnswer(func(_ *fakeProvider, w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.WriteHeader(400)
		io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error"}}`)
	})
	b.want(b.call(1, key, hello), 400, "")
	want("a failed call", "call failed 1")
	b.fake.setAnswer(func(_ *fakeProvider, w http.ResponseWriter, _ *http.Request, _ []byte) { hangUp(w) })
	b.want(b.call(1, key, hello), 529, "")
	want("a call whose end was not seen", "call unseen 1")
	cost += b.last(kindCall).Cost
	if got := testutil.ToFloat64(metrics.charged); got != inMicros(cost) {
		t.Errorf("charged %v micros, want %v", got, inMicros(cost))
	}
	answerWith(`{"input_tokens":10,"output_tokens":5,"new_tokens":1}`)
	two := b.open(2, 1_000_000)
	b.want(b.call(2, two, hello), 200, "message")
	want("a report that cannot be priced", "call unpriced 1")
	b.want(b.call(2, two, hello), 402, "")
	want("a stopped launch", "refused stopped 1")
	answerWith(`{"input_tokens":10,"output_tokens":5}`)

	b.want(b.call(3, b.open(3, 1), hello), 402, "")
	want("no money", "refused out_of_money 1")
	b.want(b.call(1, key, withField(`"turbo":true`)), 403, "")
	b.want(b.post(1, key, "/v1/messages/count_tokens", withField(`"turbo":true`)), 403, "")
	want("an unknown field", "refused not_allowed 2")
	b.want(b.call(1, key, strings.Replace(hello, "plain", "unknown", 1)), 403, "")
	want("a model without a price", "refused no_price 1")
	b.want(b.call(1, key, `{`), 400, "")
	want("half a request", "refused bad_json 1")
	b.want(b.call(1, key, strings.Repeat(" ", maxRequest+1)), 413, "")
	want("a large request", "refused too_large 1")
	pdf := withBlock(`{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"AAAA"}}`)
	for _, status := range []int{200, 500} { // no number, and no answer
		b.fake.setCount(func(w http.ResponseWriter, _ []byte) { w.WriteHeader(status); io.WriteString(w, `{}`) })
		if got := b.call(1, key, pdf); got.status < 500 {
			t.Errorf("without a count: %+v", got)
		}
		want("no count", "refused no_count 1")
	}
	b.want(b.call(1, two, hello), 401, "")
	want("another launch's key", "refused bad_key 1")
	b.want(b.post(1, key, "/v1/models", ""), 404, "")
	want("another path", "refused unknown_path 1")
	b.pack(1, "GET", "/packages/npm/unknown")
	want("a package that no lock file names", "refused package 1")
	b.m.Pause()
	b.want(b.call(1, key, hello), 529, "")
	want("a pause", "refused paused 1")
	b.m.Resume()
	a := b.m.account(1)
	for range cap(a.slots) {
		a.slots <- struct{}{}
	}
	b.want(b.call(1, key, hello), 429, "")
	want("too many calls", "refused busy 1")
	for range cap(a.slots) {
		<-a.slots
	}

	for target, reason := range map[string]string{"evil.example:443": "host", "git.example.com:22": "host", "10.0.0.1:443": "host", "private.example.com:443": "unreachable"} {
		b.tunnel(1, target, "")
		want(target, "refused "+reason+" 1")
	}
	_, r, _ := b.tunnel(1, "git.example.com:443", tlsHello("drop.evil.example", nil))
	io.ReadAll(r)
	want("another name in the tunnel", "refused tls_hello 1")
	conn, r, _ := b.tunnel(1, "git.example.com:443", tlsHello("git.example.com", nil))
	conn.CloseWrite()
	io.ReadAll(r)
	conn, r, _ = b.tunnel(1, "git.example.com:443", "")
	conn.CloseWrite() // the agent has changed its mind
	io.ReadAll(r)
	if got := up(); got != "" {
		t.Errorf("tunnels that nobody refused: %q", got)
	}

	b.m.Close(1)
	req, _ := http.NewRequest("POST", "http://"+b.m.Addr().String()+"/v1/messages", strings.NewReader(hello))
	req.Header.Set("X-Api-Key", key)
	b.want(do(http.DefaultClient, req), 403, "")
	want("an ended launch", "refused ended 1")
	four := b.open(4, 1_000_000)
	b.m.journal.file.Close()
	b.want(b.call(4, four, hello), 500, "")
	want("a broken journal", "refused journal 1")

	// A provider that is not there. The last meter is used up, so a new one.
	lost := newBed(t, func(c *Config) { c.Metrics = metrics }, nil)
	key = lost.open(1, 1_000_000)
	lost.fake.srv.Close()
	lost.want(lost.call(1, key, hello), 529, "")
	want("a call that never left", "call unsent 1")

	for _, l := range callOutcomes {
		if !seen["call/"+l] {
			t.Errorf("no call ended as %s", l)
		}
	}
	for _, l := range refusalReasons {
		if !seen["refused/"+l] && l != refusedOther {
			t.Errorf("nothing was refused as %s", l)
		}
	}
	// Whatever happened, no other label came up.
	if got := testutil.CollectAndCount(metrics.calls) + testutil.CollectAndCount(metrics.refusals); got != len(callOutcomes)+len(refusalReasons) {
		t.Errorf("there are %d series", got)
	}
	if problems, err := testutil.GatherAndLint(reg); err != nil || len(problems) > 0 {
		t.Errorf("%v, %v", problems, err)
	}
}

// TestOpenReservations follows the gauges through the life of two launches and
// a restart of the meter.
func TestOpenReservations(t *testing.T) {
	metrics, reg, _ := meterMetrics()
	gauges := func(what string, launches int, micros float64) {
		t.Helper()
		if err := testutil.GatherAndCompare(reg, strings.NewReader(fmt.Sprintf(`
# HELP worklode_meter_open_reservations Launches that have a reservation and have not ended.
# TYPE worklode_meter_open_reservations gauge
worklode_meter_open_reservations %d
# HELP worklode_meter_open_reservations_micros What the open reservations still allow to be spent, in millionths of a USD. Calls under way are part of it.
# TYPE worklode_meter_open_reservations_micros gauge
worklode_meter_open_reservations_micros %v
`, launches, micros)), "worklode_meter_open_reservations", "worklode_meter_open_reservations_micros"); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	gauges("no meter", 0, 0)
	b := newBed(t, func(c *Config) { c.Metrics = metrics }, nil)
	gauges("no launch", 0, 0)
	key := b.open(1, 1_000_000)
	b.open(2, 500_000)
	gauges("two launches", 2, 1_500_000)
	b.fake.setAnswer(func(f *fakeProvider, w http.ResponseWriter, _ *http.Request, body []byte) {
		gauges("a call under way", 2, 1_500_000)
		f.reply(w, body, `{"input_tokens":0,"output_tokens":1000000}`)
	})
	b.want(b.call(1, key, strings.Replace(strings.Replace(hello, "plain", "small", 1), "1000", "1000000", 1)), 200, "message")
	gauges("after a call", 2, 1_000_000)
	b.m.Shutdown()
	b.start()
	gauges("after a restart", 2, 1_000_000)
	if _, err := b.m.Close(1); err != nil {
		t.Fatal(err)
	}
	gauges("one has ended", 1, 500_000)
}

// TestAgentThatLeavesIsNotRefused gives up while the call waits for money.
func TestAgentThatLeavesIsNotRefused(t *testing.T) {
	metrics, _, up := meterMetrics()
	b := newBed(t, func(c *Config) { c.Metrics = metrics }, nil)
	key := b.open(1, 1_000_000)
	a := b.m.account(1)
	a.mu.Lock()
	a.held = a.reserved // as if by another call
	a.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", "http://meter/v1/messages", strings.NewReader(hello))
	req.Header.Set("X-Api-Key", key)
	done := make(chan answer)
	go func() { done <- do(b.socketClient(1), req) }()
	eventually(t, "a call that waits", func() bool { a.mu.Lock(); defer a.mu.Unlock(); return len(a.queue) == 1 })
	cancel()
	<-done
	eventually(t, "the end of the wait", func() bool { return len(a.slots) == 0 })
	if got := up(); got != "" {
		t.Errorf("counted as %q", got)
	}
}
