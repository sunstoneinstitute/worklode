package localbus

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// upstream is a fake Worklode server: the event stream and the bounded
// event read over one in-memory log.
type upstream struct {
	*httptest.Server
	mu        sync.Mutex
	events    []model.EventStreamFrame
	changed   chan struct{}
	streams   int      // stream requests seen
	lastIDs   []string // their Last-Event-ID headers
	listCalls int
}

func newUpstream(t *testing.T) *upstream {
	u := &upstream{changed: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/events/stream", u.stream)
	mux.HandleFunc("GET /api/v1/events", u.list)
	u.Server = httptest.NewServer(mux)
	t.Cleanup(u.Close)
	return u
}

// add appends events to the log, attributed to project.
func (u *upstream) add(project string, n int, payload string) []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	var ids []int64
	for range n {
		id := int64(len(u.events) + 1)
		u.events = append(u.events, model.EventStreamFrame{
			Event: model.Event{ID: id, Source: "test", Type: "t.ev", ExternalID: fmt.Sprint(id),
				Payload: json.RawMessage(`{"p":"` + payload + `"}`), ReceivedAt: time.Now().UTC()},
			Attribution: model.EventAttribution{Kind: model.EventEntityProject, ID: project, Project: project},
		})
		ids = append(ids, id)
	}
	close(u.changed)
	u.changed = make(chan struct{})
	return ids
}

func (u *upstream) stream(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	u.streams++
	u.lastIDs = append(u.lastIDs, r.Header.Get("Last-Event-ID"))
	cursor := int64(len(u.events))
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		cursor, _ = strconv.ParseInt(v, 10, 64)
	}
	u.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	w.(http.Flusher).Flush()
	for {
		u.mu.Lock()
		pending := slices.Clone(u.events[min(cursor, int64(len(u.events))):])
		changed := u.changed
		u.mu.Unlock()
		for _, f := range pending {
			data, _ := json.Marshal(f)
			fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", f.ID, f.Type, data)
			cursor = f.ID
		}
		w.(http.Flusher).Flush()
		select {
		case <-changed:
		case <-r.Context().Done():
			return
		}
	}
}

// list serves pages of two events, so a backfill has to page.
func (u *upstream) list(w http.ResponseWriter, r *http.Request) {
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	u.mu.Lock()
	u.listCalls++
	resp := model.EventListResponse{Events: []model.Event{}, Attributions: []model.EventAttribution{}}
	for _, f := range u.events {
		if f.ID > after && len(resp.Events) < 2 {
			resp.Events = append(resp.Events, f.Event)
			resp.Attributions = append(resp.Attributions, f.Attribution)
			resp.NextAfter = f.ID
		}
	}
	u.mu.Unlock()
	_ = json.NewEncoder(w).Encode(resp)
}

func (u *upstream) snapshot() (streams int, lastIDs []string, listCalls int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.streams, slices.Clone(u.lastIDs), u.listCalls
}

// waitStreams waits until the bus has opened n streams.
func (u *upstream) waitStreams(t *testing.T, n int) {
	t.Helper()
	eventually(t, func() bool { s, _, _ := u.snapshot(); return s >= n })
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("condition not met within 5s")
}

// socketPath is a short path: a Unix socket path is limited to about 104
// bytes, which t.TempDir can exceed on macOS.
func socketPath(t *testing.T) string {
	dir, err := os.MkdirTemp("", "lb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "lode", "eventbus-test.sock")
}

func testConfig(u *upstream, sock string) Config {
	return Config{
		Client:  cli.NewClient(cli.Config{ServerURL: u.URL, Token: "wl_" + strings.Repeat("a", 40)}),
		Socket:  sock,
		Window:  24 * time.Hour,
		Idle:    time.Minute,
		Release: "v1",
	}
}

// start runs a bus and returns the channel its Run result arrives on. The
// bus stops at test cleanup.
func start(t *testing.T, cfg Config) <-chan error {
	ctx, cancel := context.WithCancel(context.Background())
	done, stopped := make(chan error, 1), make(chan struct{})
	go func() { done <- Run(ctx, cfg); close(stopped) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Error("bus did not stop")
		}
	})
	return done
}

type conn struct {
	net.Conn
	sc *bufio.Scanner
}

func subscribe(t *testing.T, sock string, sub model.EventBusSubscription) *conn {
	t.Helper()
	var c net.Conn
	eventually(t, func() bool {
		var err error
		c, err = net.Dial("unix", sock)
		return err == nil
	})
	t.Cleanup(func() { c.Close() })
	line, _ := json.Marshal(sub)
	if _, err := c.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(c)
	sc.Buffer(nil, maxLine)
	return &conn{c, sc}
}

// read returns the ids of the next n events.
func (c *conn) read(t *testing.T, n int) []int64 {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var ids []int64
	for len(ids) < n && c.sc.Scan() {
		var f model.EventStreamFrame
		if err := json.Unmarshal(c.sc.Bytes(), &f); err != nil {
			t.Fatalf("decode %s: %v", c.sc.Bytes(), err)
		}
		ids = append(ids, f.ID)
	}
	if len(ids) < n {
		t.Fatalf("read %v, want %d events (err %v)", ids, n, c.sc.Err())
	}
	return ids
}

func ptr(v int64) *int64 { return &v }

func TestTwoBusesOneWins(t *testing.T) {
	u := newUpstream(t)
	sock := socketPath(t)
	a, b := start(t, testConfig(u, sock)), start(t, testConfig(u, sock))
	var lost error
	select {
	case lost = <-a:
	case lost = <-b:
	case <-time.After(5 * time.Second):
	}
	if !errors.Is(lost, ErrLocked) {
		t.Fatalf("one bus returned %v, want ErrLocked", lost)
	}
	c1 := subscribe(t, sock, model.EventBusSubscription{})
	c2 := subscribe(t, sock, model.EventBusSubscription{})
	u.waitStreams(t, 1)
	time.Sleep(50 * time.Millisecond) // both subscriptions registered
	ids := u.add("p1", 2, "x")
	for _, c := range []*conn{c1, c2} {
		if got := c.read(t, 2); !slices.Equal(got, ids) {
			t.Fatalf("client got %v, want %v", got, ids)
		}
	}
	if s, _, _ := u.snapshot(); s != 1 {
		t.Fatalf("upstream streams = %d, want 1 shared by both clients", s)
	}
}

func TestProjectSubscription(t *testing.T) {
	u := newUpstream(t)
	sock := socketPath(t)
	start(t, testConfig(u, sock))
	c := subscribe(t, sock, model.EventBusSubscription{Project: "p1"})
	u.waitStreams(t, 1)
	time.Sleep(50 * time.Millisecond)
	u.add("p2", 1, "x")
	want := u.add("p1", 1, "x")
	u.add("p2", 1, "x")
	want = append(want, u.add("p1", 1, "x")...)
	if got := c.read(t, 2); !slices.Equal(got, want) {
		t.Fatalf("got %v, want only p1's %v", got, want)
	}
}

func TestReplayFromFileAndBackfill(t *testing.T) {
	u := newUpstream(t)
	sock := socketPath(t)
	u.add("p1", 5, "old") // before the bus: only the server has 1..5
	start(t, testConfig(u, sock))
	live := subscribe(t, sock, model.EventBusSubscription{})
	u.waitStreams(t, 1)
	time.Sleep(50 * time.Millisecond)
	u.add("p1", 2, "new") // 6, 7: in the bus's window
	live.read(t, 2)

	_, _, before := u.snapshot()
	inside := subscribe(t, sock, model.EventBusSubscription{After: ptr(6)})
	if got := inside.read(t, 1); !slices.Equal(got, []int64{7}) {
		t.Fatalf("replay after 6 = %v, want [7]", got)
	}
	if _, _, calls := u.snapshot(); calls != before {
		t.Fatalf("a replay inside the window read the server %d times", calls-before)
	}

	older := subscribe(t, sock, model.EventBusSubscription{After: ptr(2)})
	if got := older.read(t, 5); !slices.Equal(got, []int64{3, 4, 5, 6, 7}) {
		t.Fatalf("replay after 2 = %v, want backfill 3..5 then the window's 6, 7", got)
	}
	if _, _, calls := u.snapshot(); calls-before < 2 {
		t.Fatalf("backfill read %d pages, want it to page on next_after", calls-before)
	}
	// Live events follow the replay.
	next := u.add("p1", 1, "x")
	if got := older.read(t, 1); !slices.Equal(got, next) {
		t.Fatalf("live after replay = %v, want %v", got, next)
	}
}

func TestRestartResumesAndPrunes(t *testing.T) {
	u := newUpstream(t)
	sock := socketPath(t)
	u.add("p1", 3, "x")
	window := strings.TrimSuffix(sock, ".sock") + ".events"
	if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
		t.Fatal(err)
	}
	var lines []byte
	for i, age := range []time.Duration{48 * time.Hour, time.Hour} {
		f := model.EventStreamFrame{Event: model.Event{ID: int64(i + 1), Type: "t.ev", ReceivedAt: time.Now().Add(-age)}}
		b, _ := json.Marshal(f)
		lines = append(append(lines, b...), '\n')
	}
	if err := os.WriteFile(window, lines, 0o600); err != nil {
		t.Fatal(err)
	}

	start(t, testConfig(u, sock))
	u.waitStreams(t, 1)
	if _, ids, _ := u.snapshot(); ids[0] != "2" {
		t.Fatalf("Last-Event-ID = %q, want 2, the file's newest event", ids[0])
	}
	eventually(t, func() bool { // 3 arrives from the resumed stream
		frames, _ := readWindow(window)
		var ids []int64
		for _, f := range frames {
			ids = append(ids, f.ID)
		}
		return slices.Equal(ids, []int64{2, 3})
	})

	for path, want := range map[string]os.FileMode{
		filepath.Dir(sock): 0o700 | os.ModeDir,
		sock:               0o600 | os.ModeSocket,
		window:             0o600,
	} {
		if fi, err := os.Stat(path); err != nil || fi.Mode() != want {
			t.Errorf("%s: mode %v (%v), want %v", path, fi.Mode(), err, want)
		}
	}
}

func TestSlowClientIsClosed(t *testing.T) {
	u := newUpstream(t)
	sock := socketPath(t)
	start(t, testConfig(u, sock))
	slow := subscribe(t, sock, model.EventBusSubscription{})
	fast := subscribe(t, sock, model.EventBusSubscription{})
	u.waitStreams(t, 1)
	time.Sleep(50 * time.Millisecond)

	payload := strings.Repeat("x", 1024) // fills the slow client's socket buffer
	total := 0
	for range 40 {
		u.add("p1", 50, payload)
		total += 50
		fast.read(t, 50)
	}
	// The slow client gets what was buffered, then EOF.
	_ = slow.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := io.Copy(io.Discard, slow)
	if err != nil {
		t.Fatalf("slow client read %d bytes then %v, want EOF", n, err)
	}
	if n >= int64(total*len(payload)) {
		t.Fatalf("slow client read %d bytes, want fewer than all %d events", n, total)
	}
	more := u.add("p1", 1, "x")
	if got := fast.read(t, 1); !slices.Equal(got, more) {
		t.Fatalf("fast client got %v, want %v", got, more)
	}
}

func TestIdleExit(t *testing.T) {
	u := newUpstream(t)
	sock := socketPath(t)
	cfg := testConfig(u, sock)
	cfg.Idle = 200 * time.Millisecond
	done := start(t, cfg)
	c := subscribe(t, sock, model.EventBusSubscription{})
	time.Sleep(400 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("bus exited with a client connected: %v", err)
	default:
	}
	c.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want nil after the idle timeout", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bus did not exit after its idle timeout")
	}
	if _, err := os.Stat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left behind: %v", err)
	}
}

func TestOtherReleaseStopsBus(t *testing.T) {
	u := newUpstream(t)
	sock := socketPath(t)
	done := start(t, testConfig(u, sock))
	c := subscribe(t, sock, model.EventBusSubscription{Release: "v2"})
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if !c.sc.Scan() {
		t.Fatalf("no close line before the close: %v", c.sc.Err())
	}
	var cl model.EventBusClose
	if err := json.Unmarshal(c.sc.Bytes(), &cl); err != nil || cl.Close != model.EventBusCloseRelease {
		t.Fatalf("first line %q, want a release close", c.sc.Bytes())
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bus kept running for a client of another release")
	}
}
