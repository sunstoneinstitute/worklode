package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/localbus"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// syncBuffer is a bytes.Buffer safe to read from the test while the follow
// goroutine writes to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// followCmd builds a bare command carrying ctx and the --json flag
// followEvents reads, writing to out.
func followCmd(ctx context.Context, out *syncBuffer, asJSON bool) *cobra.Command {
	cmd := &cobra.Command{}
	cmd.SetContext(ctx)
	cmd.SetOut(out)
	cmd.Flags().Bool("json", asJSON, "")
	return cmd
}

// waitFor polls out until it contains want, or fails.
func waitFor(t *testing.T, out *syncBuffer, want string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if strings.Contains(out.String(), want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("follow output never contained %q; got:\n%s", want, out.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// eventBusUpstream is a fake Worklode server for a bus under test: a stream
// that sends nothing, so every event reaches a client through the bus's
// backfill from the bounded read, in id order.
func eventBusUpstream(t *testing.T, frames ...model.EventStreamFrame) string {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/events/stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("GET /api/v1/events", func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		resp := model.EventListResponse{Events: []model.Event{}, Attributions: []model.EventAttribution{}}
		for _, f := range frames {
			if f.ID > after {
				resp.Events = append(resp.Events, f.Event)
				resp.Attributions = append(resp.Attributions, f.Attribution)
				resp.NextAfter = f.ID
			}
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts.URL
}

// busEvent is event id attributed to task in project, or to the project
// itself when task is empty.
func busEvent(id int64, project, task string) model.EventStreamFrame {
	a := model.EventAttribution{Kind: model.EventEntityProject, ID: project, Project: project}
	if task != "" {
		a = model.EventAttribution{Kind: model.EventEntityTask, ID: task, Project: project}
	}
	return model.EventStreamFrame{
		Event: model.Event{ID: id, Source: "test", Type: "t.ev", ExternalID: fmt.Sprintf("ext-%d", id),
			Payload: json.RawMessage(`{}`), ReceivedAt: time.Now().UTC()},
		Attribution: a,
	}
}

// busSocket is a short socket path: a Unix socket path is limited to about
// 104 bytes, which t.TempDir can exceed on macOS.
func busSocket(t *testing.T) string {
	dir, err := os.MkdirTemp("", "eb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "lode", "eventbus-test.sock")
}

// runBus runs a bus of release on sock until the returned stop is called or
// the test ends. The channel closes when the bus exits.
func runBus(t *testing.T, upstream, sock, release string) (stop func(), exited <-chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = localbus.Run(ctx, localbus.Config{
			Client:  cli.NewClient(cli.Config{ServerURL: upstream, Token: "wl_" + strings.Repeat("a", 40)}),
			Socket:  sock,
			Window:  time.Hour,
			Idle:    time.Minute,
			Release: release,
		})
	}()
	stop = func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("bus did not stop")
		}
	}
	t.Cleanup(stop)
	// Return once the socket answers, so a client never races the bus's
	// listen into starting a second bus it would then follow instead.
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			break
		}
	}
	return stop, done
}

// testEventBus is the client side of a bus of release "v1" on a temporary
// socket. Its Start runs a bus in-process and counts the starts.
func testEventBus(t *testing.T, upstream string) (cli.EventBus, *atomic.Int32) {
	sock := busSocket(t)
	var starts atomic.Int32
	return cli.EventBus{Socket: sock, Release: "v1", Start: func() (<-chan struct{}, error) {
		starts.Add(1)
		_, exited := runBus(t, upstream, sock, "v1")
		return exited, nil
	}}, &starts
}

// follow runs followEvents in the background and returns its result channel
// and the cancel that ends it as Ctrl-C would.
func follow(t *testing.T, bus cli.EventBus, sub model.EventBusSubscription, out *syncBuffer, asJSON bool) (<-chan error, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- followEvents(followCmd(ctx, out, asJSON), bus, sub) }()
	return done, cancel
}

func afterID(id int64) *int64 { return &id }

// TestEventTailFollowProjectJSON covers `--follow --project <id> --json`:
// NDJSON, one event and its attribution per line, of that project only.
func TestEventTailFollowProjectJSON(t *testing.T) {
	up := eventBusUpstream(t, busEvent(1, "alpha", ""), busEvent(2, "beta", ""), busEvent(3, "alpha", "AL-1"))
	bus, _ := testEventBus(t, up)
	out := &syncBuffer{}
	done, cancel := follow(t, bus, model.EventBusSubscription{Project: "alpha", After: afterID(0)}, out, true)

	waitFor(t, out, "ext-3")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("followEvents after cancel = %v, want nil (Ctrl-C exits 0)", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("NDJSON lines = %d, want 2 (alpha's events only):\n%s", len(lines), out.String())
	}
	for i, line := range lines {
		var f model.EventStreamFrame
		if err := json.Unmarshal([]byte(line), &f); err != nil {
			t.Fatalf("line %d is not one JSON event (%v): %s", i, err, line)
		}
		if f.Attribution.Project != "alpha" {
			t.Errorf("line %d attribution project = %q, want alpha", i, f.Attribution.Project)
		}
	}
}

// TestEventTailFollowTask covers `--task` narrowing in the table form.
func TestEventTailFollowTask(t *testing.T) {
	up := eventBusUpstream(t, busEvent(1, "alpha", "AL-1"), busEvent(2, "alpha", "AL-2"), busEvent(3, "alpha", "AL-1"))
	bus, _ := testEventBus(t, up)
	out := &syncBuffer{}
	done, cancel := follow(t, bus, model.EventBusSubscription{Task: "AL-1", After: afterID(0)}, out, false)

	waitFor(t, out, "ext-3")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("followEvents after cancel = %v, want nil", err)
	}
	got := out.String()
	if !strings.Contains(got, "EXTERNAL_ID") || !strings.Contains(got, "ext-1") || strings.Contains(got, "ext-2") {
		t.Fatalf("follow --task AL-1 output, want the header, ext-1 and ext-3, not ext-2:\n%s", got)
	}
}

// TestEventTailFollowAfter covers `--after` resume: only events after it.
func TestEventTailFollowAfter(t *testing.T) {
	up := eventBusUpstream(t, busEvent(1, "alpha", ""), busEvent(2, "alpha", ""), busEvent(3, "alpha", ""))
	bus, _ := testEventBus(t, up)
	out := &syncBuffer{}
	done, cancel := follow(t, bus, model.EventBusSubscription{After: afterID(1)}, out, true)

	waitFor(t, out, "ext-3")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("followEvents after cancel = %v, want nil", err)
	}
	if got := out.String(); strings.Contains(got, "ext-1") || !strings.Contains(got, "ext-2") {
		t.Fatalf("follow --after 1, want ext-2 and ext-3 only:\n%s", got)
	}
}

// TestEventTailFollowStartsBus covers starting the bus when none runs, and
// replacing a bus of another release, which exits on seeing this client
// (WL-REQ-1922).
func TestEventTailFollowStartsBus(t *testing.T) {
	up := eventBusUpstream(t, busEvent(1, "alpha", ""))
	for _, old := range []string{"", "v0"} {
		t.Run("running="+old, func(t *testing.T) {
			bus, starts := testEventBus(t, up)
			if old != "" {
				runBus(t, up, bus.Socket, old)
			}
			out := &syncBuffer{}
			done, cancel := follow(t, bus, model.EventBusSubscription{After: afterID(0)}, out, false)
			waitFor(t, out, "ext-1")
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("followEvents after cancel = %v, want nil", err)
			}
			// Replacing a bus may start a second one that loses the lock
			// race to the exiting bus.
			if n := starts.Load(); n < 1 || (old == "" && n != 1) {
				t.Errorf("buses started = %d, want 1", n)
			}
		})
	}
}

// TestEventTailFollowBusClose covers the bus closing the connection: not a
// success, and the error names the last event delivered so a supervisor can
// restart with --after.
func TestEventTailFollowBusClose(t *testing.T) {
	up := eventBusUpstream(t, busEvent(1, "alpha", ""), busEvent(2, "alpha", ""))
	bus, _ := testEventBus(t, up)
	stop, _ := runBus(t, up, bus.Socket, "v1")
	out := &syncBuffer{}
	done, _ := follow(t, bus, model.EventBusSubscription{After: afterID(0)}, out, false)
	waitFor(t, out, "ext-2")
	stop()

	err := <-done
	if !errors.Is(err, cli.ErrEventBusClosed) {
		t.Fatalf("followEvents on a closed bus = %v, want ErrEventBusClosed", err)
	}
	if !strings.Contains(err.Error(), "--after 2") {
		t.Errorf("error does not name the last event delivered: %v", err)
	}
}

// TestEventTailFollowBusGone covers a bus that closes with no close line and
// no event delivered: an error that tells the user to restart with --after.
func TestEventTailFollowBusGone(t *testing.T) {
	up := eventBusUpstream(t)
	bus, _ := testEventBus(t, up)
	stop, _ := runBus(t, up, bus.Socket, "v1")
	out := &syncBuffer{}
	done, _ := follow(t, bus, model.EventBusSubscription{}, out, false)
	time.Sleep(200 * time.Millisecond)
	stop()

	err := <-done
	if !errors.Is(err, cli.ErrEventBusClosed) || !strings.Contains(err.Error(), "restart with --after") {
		t.Fatalf("followEvents on a closed bus = %v, want ErrEventBusClosed naming --after", err)
	}
}

// TestReadEventsPages covers `lode event tail` without --follow: it pages on
// next_after (WL-REQ-1921) past pages the server filtered down, and stops at
// the limit or at a page with no next_after.
func TestReadEventsPages(t *testing.T) {
	// Pages keyed by after: a filtered page, an empty one past hidden events,
	// then the horizon.
	pages := map[string]model.EventListResponse{
		"":   {Events: []model.Event{{ID: 1}}, NextAfter: 5},
		"5":  {Events: []model.Event{}, NextAfter: 9},
		"9":  {Events: []model.Event{{ID: 10}, {ID: 12}}, NextAfter: 12},
		"12": {Events: []model.Event{}},
	}
	var afters []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		after := r.URL.Query().Get("after")
		afters = append(afters, after+"/"+r.URL.Query().Get("limit"))
		json.NewEncoder(w).Encode(pages[after])
	}))
	t.Cleanup(ts.Close)
	c := cli.NewClient(cli.Config{ServerURL: ts.URL, Token: "wl_" + strings.Repeat("a", 40)})

	resp, err := readEvents(context.Background(), c, model.EventListParams{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Events) != 3 || resp.NextAfter != 12 {
		t.Errorf("events %v, next_after %d; want 3 events, 12", resp.Events, resp.NextAfter)
	}
	if want := []string{"/10", "5/9", "9/9", "12/7"}; strings.Join(afters, " ") != strings.Join(want, " ") {
		t.Errorf("requests (after/limit) = %v, want %v", afters, want)
	}

	afters = nil
	if resp, err = readEvents(context.Background(), c, model.EventListParams{}, 1); err != nil || len(resp.Events) != 1 {
		t.Fatalf("limit 1: %v, %v", resp.Events, err)
	}
	if len(afters) != 1 {
		t.Errorf("limit 1 made %d requests, want 1", len(afters))
	}
}

// Without --after, tail is a real tail: the server's newest --limit events,
// oldest first (WL-REQ-1921).
func TestEventTailPrintsNewestEvents(t *testing.T) {
	all := []model.Event{{ID: 1}, {ID: 2}, {ID: 3}, {ID: 4}, {ID: 5}}
	var query string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		q := r.URL.Query()
		n, _ := strconv.Atoi(q.Get("limit"))
		n = min(n, len(all))
		evs := all
		if q.Get("latest") == "true" {
			evs = all[len(all)-n:]
		} else {
			evs = all[:n]
		}
		json.NewEncoder(w).Encode(model.EventListResponse{Events: evs, NextAfter: 5})
	}))
	t.Cleanup(ts.Close)
	t.Setenv("LODE_SERVER", ts.URL)
	t.Setenv("LODE_TOKEN", "wl_"+strings.Repeat("a", 40))

	out, err := runLode(t, "event", "tail", "--limit", "2", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var resp model.EventListResponse
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Events) != 2 || resp.Events[0].ID != 4 || resp.Events[1].ID != 5 {
		t.Errorf("events %v, want 4 and 5 (query %q)", resp.Events, query)
	}
	if !strings.Contains(query, "latest=true") {
		t.Errorf("query %q lacks latest=true", query)
	}

	if _, err := runLode(t, "event", "tail", "--after", "3", "--json"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(query, "latest") {
		t.Errorf("--after query %q must not ask for latest", query)
	}
}
