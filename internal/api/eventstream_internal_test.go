package api

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// SetStreamPollInterval shortens the stream's poll interval for the rest of
// this test binary's run. Exported from a package-internal test file so the
// external api_test package can reach an unexported knob without the knob
// becoming part of the server's configuration surface.
//
// It does not restore the previous value on Cleanup: every caller in
// eventstream_test.go asks for the same fast interval, and under
// t.Parallel() several of them are set concurrently, so a save-and-restore
// pattern raced — whichever test finished first put the default (or another
// test's snapshot) back while its siblings were still mid-stream, starving
// their poll loop and producing a spurious "no stream message" timeout
// (WL-438). No test depends on the production default being restored, so the
// simplest fix is to only ever move the interval down and leave it there.
func SetStreamPollInterval(t *testing.T, d time.Duration) {
	t.Helper()
	streamPollInterval.Store(int64(d))
}

// SetStreamHeartbeatInterval is SetStreamPollInterval for the heartbeat.
func SetStreamHeartbeatInterval(t *testing.T, d time.Duration) {
	t.Helper()
	streamHeartbeatInterval.Store(int64(d))
}

// TestStreamPageSizeWithinStoreCap pins the dependency streamHead's
// termination condition rests on. streamHead stops when a page comes back
// short; if streamPageSize ever exceeded the store's own cap, every page
// would look short and a bare follow would take the last id of the first page
// as the head — then replay an arbitrary backlog, silently. The compile-time
// assertion in eventstream.go is the real guard; this test is what names the
// failure if someone deletes it.
func TestStreamPageSizeWithinStoreCap(t *testing.T) {
	t.Parallel()
	if streamPageSize > store.MaxEventListLimit {
		t.Fatalf("streamPageSize = %d exceeds store.MaxEventListLimit = %d: "+
			"streamHead would read every page as short and stop at the first",
			streamPageSize, store.MaxEventListLimit)
	}
}

// TestWriteEventFrameStripsLineBreaks is the unit-level half of
// TestEventStreamTypeCannotInjectFrames: whatever an event type contains, the
// frame it produces has exactly the four lines a frame has.
func TestWriteEventFrameStripsLineBreaks(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	err := writeEventFrame(&buf, store.Event{
		ID:      7,
		Type:    "a\r\nevent: forged\r\ndata: {}\r\n\r\nb",
		Payload: []byte(`{"k":"v"}`),
	}, model.EventAttribution{})
	if err != nil {
		t.Fatalf("writeEventFrame: %v", err)
	}
	got := buf.String()
	if !strings.HasSuffix(got, "\n\n") {
		t.Fatalf("frame does not end in a blank line: %q", got)
	}
	lines := strings.Split(strings.TrimSuffix(got, "\n\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("frame has %d lines, want 3 (id, event, data): %q", len(lines), got)
	}
	if lines[1] != "event: aevent: forgeddata: {}b" {
		t.Fatalf("event line = %q, want the type with every line break removed", lines[1])
	}
}

// TestWriteEventFrameReportsEncodeFailure pins that an unencodable payload is
// reported as an encoding fault and not as the client hanging up — the
// handler branches on it to decide whether anything gets logged.
func TestWriteEventFrameReportsEncodeFailure(t *testing.T) {
	t.Parallel()
	err := writeEventFrame(io.Discard, store.Event{ID: 9, Type: "bad", Payload: []byte(`{"unterminated`)}, model.EventAttribution{})
	if !errors.Is(err, errEncodeEvent) {
		t.Fatalf("writeEventFrame with an invalid payload = %v, want errEncodeEvent", err)
	}
}

func TestObserveEventStream(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := &server{}
	s.initMetrics(reg)
	active := s.eventStreamsActive.WithLabelValues("log")

	if got := testutil.ToFloat64(active); got != 0 {
		t.Fatalf("streams active before any stream = %v, want 0 (pre-initialised, not no-data)", got)
	}

	s.observeEventStreamOpen("log")
	s.observeEventStreamOpen("log")
	if got := testutil.ToFloat64(active); got != 2 {
		t.Fatalf("streams active = %v, want 2", got)
	}
	s.observeEventStreamClose("log")
	if got := testutil.ToFloat64(active); got != 1 {
		t.Fatalf("streams active after one close = %v, want 1", got)
	}

	s.observeEventStreamSent("log", 3)
	s.observeEventStreamSent("log", 2)
	if got := testutil.ToFloat64(s.eventStreamEventsSent.WithLabelValues("log")); got != 5 {
		t.Fatalf("events sent = %v, want 5", got)
	}

	s.observeEventStreamClosed("progress", "overflow")
	if got := testutil.ToFloat64(s.eventStreamClosed.WithLabelValues("progress", "overflow")); got != 1 {
		t.Fatalf("closed overflow = %v, want 1", got)
	}
	// Every stream and reason pair, and the rejected counter, exist before
	// anything happens: pre-initialised, not no-data.
	if got := testutil.CollectAndCount(s.eventStreamClosed); got != len(eventStreams)*len(streamCloseReasons) {
		t.Fatalf("closed series = %d, want %d", got, len(eventStreams)*len(streamCloseReasons))
	}
	if got := testutil.CollectAndCount(s.eventStreamRejected); got != len(eventStreams) {
		t.Fatalf("rejected series = %d, want %d", got, len(eventStreams))
	}
}

// TestObserveEventStreamNilSafe pins the convention every observer in this
// package follows: a *server built directly by a test, without initMetrics,
// must not panic.
func TestObserveEventStreamNilSafe(t *testing.T) {
	t.Parallel()
	s := &server{}
	s.observeEventStreamOpen("log")
	s.observeEventStreamClose("log")
	s.observeEventStreamSent("log", 1)
	s.observeEventStreamClosed("log", "client")
	s.observeEventStreamRejected("log")
}

// TestEventStreamPerActorLimit: an actor holds at most maxStreamsPerActor
// streams, the next request is 429 and counted, and another actor is
// unaffected (WL-REQ-1917).
func TestEventStreamPerActorLimit(t *testing.T) {
	t.Parallel()
	s, mux, token := newFanoutTestServer(t)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	for range maxStreamsPerActor {
		openFanoutClient(t, ts.URL, token)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/api/v1/events/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("stream %d status = %d, want 429", maxStreamsPerActor+1, resp.StatusCode)
	}
	if got := testutil.ToFloat64(s.eventStreamRejected.WithLabelValues("log")); got != 1 {
		t.Fatalf("rejected{log} = %v, want 1", got)
	}
	openFanoutClient(t, ts.URL, seedBearerToken(t, s.st, "bob", false))
}

// TestAttributedTo covers the stream's project and task filters, including
// an event that names several tasks or rules.
func TestAttributedTo(t *testing.T) {
	t.Parallel()
	task := model.EventAttribution{Kind: model.EventEntityTask, ID: "A-1", Project: "a"}
	many := model.EventAttribution{Kind: model.EventEntityTask, ID: "A-1", Project: "a",
		Tasks: []model.EventTask{{ID: "A-1", Project: "a"}, {ID: "B-1", Project: "b"}}}
	rules := model.EventAttribution{Kind: model.EventEntityRule, ID: "A-REQ-1", Project: "a",
		Rules: []model.EventRule{{ID: "A-REQ-1", Project: "a"}, {ID: "B-REQ-1", Project: "b"}}}
	idea := model.EventAttribution{Kind: model.EventEntityIdea, ID: "i", Project: "a"}
	privateIdea := model.EventAttribution{Kind: model.EventEntityIdea, ID: "i"}
	for _, c := range []struct {
		name          string
		a             model.EventAttribution
		project, task string
		want          bool
	}{
		{"no filter", privateIdea, "", "", true},
		{"project", task, "a", "", true},
		{"other project", task, "b", "", false},
		{"shared idea in project", idea, "a", "", true},
		{"private idea has no project", privateIdea, "a", "", false},
		{"task", task, "", "A-1", true},
		{"other task", task, "", "A-2", false},
		{"task filter skips ideas", idea, "", "A-1", false},
		{"any named task", many, "", "B-1", true},
		{"any named task's project", many, "b", "", true},
		{"task and project", many, "a", "B-1", false},
		{"any named rule's project", rules, "b", "", true},
		{"no named rule's project", rules, "c", "", false},
	} {
		if got := c.a.AttributedTo(c.project, c.task); got != c.want {
			t.Errorf("%s: AttributedTo = %v, want %v", c.name, got, c.want)
		}
	}
}

// newFanoutTestServer is a *server serving every /api/v1 route with metrics,
// its background context bound to the test, plus an admin token.
func newFanoutTestServer(t *testing.T) (*server, http.Handler, string) {
	t.Helper()
	SetStreamPollInterval(t, 20*time.Millisecond)
	SetStreamHeartbeatInterval(t, 50*time.Millisecond)
	s, mux := newAPIGuardTestServer(t, false, nil)
	s.bgCtx = t.Context()
	s.initMetrics(prometheus.NewRegistry())
	return s, mux, seedBearerToken(t, s.st, "alice", true)
}

// fanoutClient is one live GET /api/v1/events/stream: lines carries every
// non-empty line the server sends.
type fanoutClient struct{ lines chan string }

func openFanoutClient(t *testing.T, url, token string) fanoutClient {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url+"/api/v1/events/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d", resp.StatusCode)
	}
	c := fanoutClient{lines: make(chan string, 1024)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(c.lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if line := sc.Text(); line != "" {
				c.lines <- line
			}
		}
	}()
	t.Cleanup(func() {
		resp.Body.Close()
		for range c.lines { //nolint:revive // drain so the reader can finish
		}
		<-done
	})
	return c
}

// await reads lines until one equals want.
func (c fanoutClient) await(t *testing.T, want string) {
	t.Helper()
	deadline := time.After(15 * time.Second)
	for {
		select {
		case line, ok := <-c.lines:
			if !ok {
				t.Fatalf("stream closed before %q", want)
			}
			if line == want {
				return
			}
		case <-deadline:
			t.Fatalf("no %q within 15s", want)
		}
	}
}

func recordFanoutEvent(t *testing.T, st *store.Store, extID string) int64 {
	t.Helper()
	id, _, err := st.RecordEvent(context.Background(), "system", extID, "fanout.test", []byte(`{}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestFanoutOneLogReadPerPoll is WL-REQ-1919's cost claim: with 50
// connections open, the log is read once per poll, not once per connection,
// and every connection still receives each event.
func TestFanoutOneLogReadPerPoll(t *testing.T) {
	t.Parallel()
	s, mux, _ := newFanoutTestServer(t)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	// One actor per connection: an actor may hold only maxStreamsPerActor.
	clients := make([]fanoutClient, 50)
	for i := range clients {
		clients[i] = openFanoutClient(t, ts.URL, seedBearerToken(t, s.st, fmt.Sprintf("reader-%d", i), true))
	}
	// A heartbeat follows a read that reached the head: every connection
	// has caught up and follows the reader.
	for _, c := range clients {
		c.await(t, ":")
	}

	reads0, polls0 := s.fan.reads.Load(), s.fan.polls.Load()
	id := recordFanoutEvent(t, s.st, "fanout-1")
	for _, c := range clients {
		c.await(t, fmt.Sprintf("id: %d", id))
	}
	for s.fan.polls.Load() < polls0+20 {
		time.Sleep(10 * time.Millisecond)
	}
	reads, polls := s.fan.reads.Load()-reads0, s.fan.polls.Load()-polls0
	// One read may be counted before its poll is.
	if reads > polls+1 {
		t.Fatalf("%d log reads over %d polls with 50 connections, want one per poll", reads, polls)
	}
}

// stuckWriter is a client that stopped reading: once stuck, a write blocks
// until a write deadline is set, then fails, as a full socket would.
type stuckWriter struct {
	header   http.Header
	mu       sync.Mutex
	body     bytes.Buffer
	stuck    bool
	deadline chan struct{}
}

func (w *stuckWriter) Header() http.Header { return w.header }
func (w *stuckWriter) WriteHeader(int)     {}
func (w *stuckWriter) Flush()              {}

func (w *stuckWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	stuck := w.stuck
	if !stuck {
		w.body.Write(p)
	}
	w.mu.Unlock()
	if stuck {
		<-w.deadline
		return 0, os.ErrDeadlineExceeded
	}
	return len(p), nil
}

func (w *stuckWriter) SetWriteDeadline(time.Time) error {
	close(w.deadline)
	return nil
}

func (w *stuckWriter) live() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return strings.Contains(w.body.String(), ":\n\n")
}

func (w *stuckWriter) stop() {
	w.mu.Lock()
	w.stuck = true
	w.mu.Unlock()
}

// TestFanoutOverflowClosesSlowConnection: a connection that never reads is
// closed with reason overflow once more than streamConnBuffer events wait
// for it, and the other connections keep receiving.
func TestFanoutOverflowClosesSlowConnection(t *testing.T) {
	t.Parallel()
	s, mux, token := newFanoutTestServer(t)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	others := []fanoutClient{openFanoutClient(t, ts.URL, token), openFanoutClient(t, ts.URL, token)}
	for _, c := range others {
		c.await(t, ":")
	}

	slow := &stuckWriter{header: http.Header{}, deadline: make(chan struct{})}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/events/stream", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	served := make(chan struct{})
	go func() {
		defer close(served)
		mux.ServeHTTP(slow, req)
	}()
	for !slow.live() {
		time.Sleep(10 * time.Millisecond)
	}
	slow.stop()

	var last int64
	for i := range streamConnBuffer + streamPageSize + 50 {
		last = recordFanoutEvent(t, s.st, fmt.Sprintf("overflow-%d", i))
		// Never let more than half a buffer wait for the others: a reader that
		// falls behind hands out whole pages, and two of them overflow anyone.
		if i%(streamConnBuffer/2) == 0 {
			for _, c := range others {
				c.await(t, fmt.Sprintf("id: %d", last))
			}
		}
	}

	select {
	case <-served:
	case <-time.After(15 * time.Second):
		t.Fatal("the slow connection was not closed")
	}
	if got := testutil.ToFloat64(s.eventStreamClosed.WithLabelValues("log", "overflow")); got != 1 {
		t.Fatalf("closed{log,overflow} = %v, want 1", got)
	}
	for _, c := range others {
		c.await(t, fmt.Sprintf("id: %d", last))
	}
}
