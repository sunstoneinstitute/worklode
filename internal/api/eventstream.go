package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// eventstream.go serves GET /api/v1/events/stream: the ordered event log
// followed live over server-sent events (WL-RULE-179/WL-REQ-182), behind
// permEventStream. Each poll re-authenticates the subject and sends only the
// events it may read (WL-RULE-1918).
//
// It also holds the fan-out (WL-REQ-1919) this stream and the Progress page
// stream run on: one reader per process polls the log and hands each batch
// to every open connection, so a connection costs a goroutine and a bounded
// buffer, not a query per poll.
//
// The reader is a poller, not a listener. Every read goes through the same
// horizon-bounded store.ListEvents every other consumer uses, so a stream
// structurally cannot show an id that a later read would order before it —
// which a LISTEN/NOTIFY push, delivered at NOTIFY time rather than at
// horizon-advance time, could not promise.

const (
	// streamPageSize is the events one poll may carry. A full page means the
	// follower is behind, so the next poll happens immediately instead of
	// after a tick — a backlog drains at query speed rather than at
	// streamPageSize per interval.
	//
	// It must not exceed store.MaxEventListLimit, which ListEvents silently
	// truncates to: a request for more would come back short every time, and
	// streamHead reads a short page as "this is the head". The assertion
	// below fails the build if the store's cap is ever lowered past it —
	// a constant expression that would be negative does not convert to uint.
	streamPageSize = 200

	defaultStreamPollInterval      = time.Second
	defaultStreamHeartbeatInterval = 30 * time.Second
)

const _ = uint(store.MaxEventListLimit - streamPageSize)

// streamPollInterval and streamHeartbeatInterval are the loop's two timings,
// in nanoseconds. Atomic and overridable so a test can shorten them without
// racing a stream that is still draining; zero means "use the default".
var (
	streamPollInterval      atomic.Int64
	streamHeartbeatInterval atomic.Int64
)

func streamPoll() time.Duration {
	if d := streamPollInterval.Load(); d > 0 {
		return time.Duration(d)
	}
	return defaultStreamPollInterval
}

func streamHeartbeat() time.Duration {
	if d := streamHeartbeatInterval.Load(); d > 0 {
		return time.Duration(d)
	}
	return defaultStreamHeartbeatInterval
}

// beginEventStream is the prologue every SSE route in this package shares:
// the start cursor, the stream headers, the flush probe, and a context that
// ends when either the client hangs up or the server shuts down. The three
// routes differ in what they look up first, where they find their head, and
// which metric they count, so all of that stays with the caller.
//
// It answers the client itself on the two ways a prologue fails — a
// malformed cursor is 422, a writer that cannot flush is 500 — and reports
// ok=false when it did.
//
// name prefixes this stream's server-side log lines. unit names what the
// cursor counts, which is what the 422 tells the client it wanted. A cursor
// of -1 means the client supplied none, so the caller starts from its own
// head. stop is the caller's to defer, so the context lives as long as the
// handler does.
func (s *server) beginEventStream(w http.ResponseWriter, r *http.Request, name, unit string) (ctx context.Context, rc *http.ResponseController, cursor int64, stop func(), ok bool) {
	// Cursor parsing happens before any header, so a malformed one is an
	// ordinary 422 rather than an error mid-stream.
	cursor = -1 // -1: no cursor given, start at the head
	if v := r.URL.Query().Get("after"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeErr(w, http.StatusUnprocessableEntity, "invalid after: must be a non-negative integer "+unit)
			return nil, nil, 0, nil, false
		}
		cursor = n
	}
	// Last-Event-ID wins: it is the browser's automatic reconnect, and it
	// describes where this client actually stopped.
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeErr(w, http.StatusUnprocessableEntity, "invalid Last-Event-ID: must be a non-negative integer "+unit)
			return nil, nil, 0, nil, false
		}
		cursor = n
	}

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	// Nginx buffers proxied responses by default, which would hold a stream
	// until its buffer filled.
	h.Set("X-Accel-Buffering", "no")
	// No Connection: keep-alive. It is hop-by-hop, net/http owns it, HTTP/1.1
	// connections are keep-alive without being told, and it has no legal
	// place in an HTTP/2 response.

	// Flush the header before touching the database, so a client blocks
	// waiting for data rather than waiting to learn whether it has a stream.
	// A writer that cannot flush is a server bug (see statusWriter.Unwrap),
	// not a client one, and is reported as a plain JSON 500 — with the
	// stream headers taken back off, so the error is not mislabelled as an
	// event stream.
	rc = http.NewResponseController(w)
	if err := rc.Flush(); err != nil {
		for _, k := range []string{"Content-Type", "Cache-Control", "X-Accel-Buffering"} {
			h.Del(k)
		}
		s.log.Error(name+": response writer cannot flush", "err", err)
		writeErr(w, http.StatusInternalServerError, "streaming not supported")
		return nil, nil, 0, nil, false
	}

	// The stream ends on shutdown as well as on client hangup. bgCtx is
	// cancelled by SIGTERM, so watching it here is what lets shutdown drain
	// ordinary requests instead of cancelling every in-flight context to get
	// rid of this one (see shutdownServers in internal/cmd/serve.go).
	ctx, endStream := context.WithCancel(r.Context())
	stopBgWatch := context.AfterFunc(s.bgCtx, endStream)
	return ctx, rc, cursor, func() { stopBgWatch(); endStream() }, true
}

// streamEvents handles GET /api/v1/events/stream?type=&project=&task=&after=.
// Any actor may follow it, at most maxStreamsPerActor at once; what each one
// receives is event log visibility's decision (WL-RULE-1918), made per event
// after the filters.
//
// The start cursor is the Last-Event-ID request header when the client is
// reconnecting, else ?after=, else the current head — a bare follow shows
// what happens next, and `lode event tail --follow` supplies its own backlog
// cursor so the gap between the one-shot page and the stream is closed by the
// client that knows where it stopped.
func (s *server) streamEvents(w http.ResponseWriter, r *http.Request) {
	var p model.EventStreamParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	typ := p.Type

	actor := subjectFrom(r).ActorID
	if !s.acquireStream(actor) {
		s.observeEventStreamRejected("log")
		writeErr(w, http.StatusTooManyRequests,
			fmt.Sprintf("too many open event streams: an actor may hold %d", maxStreamsPerActor))
		return
	}
	defer s.releaseStream(actor)

	// p.After is decoded above only to catch a malformed value early; the
	// real cursor (including the Last-Event-ID header's precedence over it)
	// is beginEventStream's own concern, shared with the other SSE routes.
	ctx, rc, cursor, stop, ok := s.beginEventStream(w, r, "event stream", "event id")
	if !ok {
		return
	}
	defer stop()

	if cursor < 0 {
		var err error
		if cursor, err = s.streamHead(ctx, typ); err != nil {
			s.observeEventStreamClosed("log", s.streamEnd(ctx, "find stream head", err))
			return
		}
	}

	s.follow(ctx, w, r, rc, "log", cursor, func(ctx context.Context, sub Subject, events []store.Event, attrs []model.EventAttribution) (int, bool, error) {
		var matched []store.Event
		var matchedAttrs []model.EventAttribution
		for i, e := range events {
			if (typ == "" || e.Type == typ) && attributedTo(attrs[i], p.Project, p.Task) {
				matched, matchedAttrs = append(matched, e), append(matchedAttrs, attrs[i])
			}
		}
		shown, shownAttrs, err := s.visibleEvents(ctx, sub, matched, matchedAttrs)
		if err != nil {
			return 0, false, fmt.Errorf("decide event visibility: %w", err)
		}
		// A withheld or filtered event still moves the cursor (WL-REQ-1917).
		s.observeEventStreamWithheld("log", len(matched)-len(shown))
		if len(shown) == 0 {
			return len(events), false, nil
		}
		for i, e := range shown {
			if err := writeEventFrame(w, e, shownAttrs[i]); err != nil {
				return 0, false, streamWriteErr(err)
			}
		}
		if err := rc.Flush(); err != nil {
			return 0, false, streamWriteErr(err)
		}
		s.observeEventStreamSent("log", len(shown))
		return len(events), true, nil
	})
}

// maxStreamsPerActor is the most event streams one actor may hold open on
// one server process (WL-REQ-1917).
const maxStreamsPerActor = 8

// acquireStream takes one of actor's stream slots, or reports false when it
// holds maxStreamsPerActor already.
func (s *server) acquireStream(actor string) bool {
	f := &s.fan
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open[actor] >= maxStreamsPerActor {
		return false
	}
	if f.open == nil {
		f.open = map[string]int{}
	}
	f.open[actor]++
	return true
}

func (s *server) releaseStream(actor string) {
	f := &s.fan
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open[actor]--; f.open[actor] <= 0 {
		delete(f.open, actor)
	}
}

// attributedTo applies the stream's project and task filters to one event's
// attribution (WL-REQ-1917). An event that names several tasks matches when
// any of them does.
func attributedTo(a model.EventAttribution, project, task string) bool {
	tasks := a.Tasks
	if len(tasks) == 0 && a.Kind == model.EventEntityTask {
		tasks = []model.EventTask{{ID: a.ID, Project: a.Project}}
	}
	if task != "" {
		for _, t := range tasks {
			if t.ID == task && (project == "" || t.Project == project) {
				return true
			}
		}
		return false
	}
	if project == "" || a.Project == project {
		return true
	}
	for _, t := range tasks {
		if t.Project == project {
			return true
		}
	}
	return false
}

// streamConnBuffer is the events one connection may have waiting before the
// fan-out closes it (WL-REQ-1919).
const streamConnBuffer = 256

// errStreamOverflow ends a connection whose buffer filled: its client reads
// slower than the log is written.
var errStreamOverflow = errors.New("event stream buffer full")

// errStreamWrite marks a failed write to the client, which is how a follow
// normally ends when the client hangs up.
var errStreamWrite = errors.New("write to stream client")

// streamWriteErr wraps a frame write's error. An encoding error is ours and
// stays one; anything else is the client going away.
func streamWriteErr(err error) error {
	if errors.Is(err, errEncodeEvent) {
		return err
	}
	return fmt.Errorf("%w: %w", errStreamWrite, err)
}

// streamSend delivers one ordered slice of attributed events to a client: it
// applies the stream's filters and event log visibility (WL-RULE-1918),
// writes and flushes what is left, and says how many events it consumed and
// whether it wrote anything. A stream consumes fewer than it was given only
// to stop before an event it must read again later.
type streamSend func(ctx context.Context, sub Subject, events []store.Event, attrs []model.EventAttribution) (consumed int, wrote bool, err error)

// eventFanout is WL-REQ-1919's reader: one per server process, it reads the
// log once per poll, attributes the batch once (WL-REQ-1916), and hands it to
// every registered connection. It runs while at least one connection is
// registered and stops with the server's background context.
type eventFanout struct {
	mu      sync.Mutex
	conns   map[*streamConn]struct{}
	running bool
	// open counts each actor's open GET /api/v1/events/stream requests.
	open map[string]int

	// reads counts every stream read of the log, the reader's and a
	// connection's own catch-up alike, and polls the reader's polls. A test
	// compares the two.
	reads, polls atomic.Int64
}

// fanBatch is one poll's attributed events. after is the reader's cursor
// before the read, so a connection whose own cursor is behind it knows it
// missed events and reads them itself.
type fanBatch struct {
	after  int64
	events []store.Event
	attrs  []model.EventAttribution
}

// streamConn is one connection's side of the fan-out: the batches waiting
// for it, at most streamConnBuffer events, and a wake signal sent on every
// poll, empty or not, which is the connection's tick.
type streamConn struct {
	rc   *http.ResponseController
	wake chan struct{}

	mu      sync.Mutex
	pending []fanBatch
	size    int
	err     error // set once: overflow, or the reader failed
}

// readLog is every log read the streams make, counted.
func (s *server) readLog(ctx context.Context, f store.EventFilter) ([]store.Event, error) {
	s.fan.reads.Add(1)
	return s.st.ListEvents(ctx, f)
}

func (s *server) fanRegister(c *streamConn) {
	f := &s.fan
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.conns == nil {
		f.conns = map[*streamConn]struct{}{}
	}
	f.conns[c] = struct{}{}
	if !f.running {
		f.running = true
		go s.runFanout()
	}
}

func (s *server) fanUnregister(c *streamConn) {
	s.fan.mu.Lock()
	delete(s.fan.conns, c)
	s.fan.mu.Unlock()
}

// runFanout is the reader loop. It starts at the head: a connection catches
// up to it on its own reads, then follows the batches.
func (s *server) runFanout() {
	ctx := s.bgCtx
	ticker := time.NewTicker(streamPoll())
	defer ticker.Stop()

	cursor, err := s.st.EventLogHorizonID(ctx)
	for {
		var events []store.Event
		var attrs []model.EventAttribution
		if err == nil {
			events, err = s.readLog(ctx, store.EventFilter{After: cursor, Limit: streamPageSize})
		}
		if err == nil && len(events) > 0 {
			attrs, err = s.st.AttributeEvents(ctx, events)
		}
		if err != nil {
			s.fanStop(ctx, err)
			return
		}
		s.fan.polls.Add(1)
		if !s.fanDeliver(fanBatch{after: cursor, events: events, attrs: attrs}) {
			return
		}
		if len(events) > 0 {
			cursor = events[len(events)-1].ID
		}
		if len(events) == streamPageSize {
			continue // behind: keep draining without waiting a tick
		}
		select {
		case <-ctx.Done():
			s.fanStop(ctx, ctx.Err())
			return
		case <-ticker.C:
		}
	}
}

// fanDeliver hands b to every connection. A connection whose buffer would
// overflow is closed and dropped, and never holds up the reader or another
// connection. It reports false, and marks the reader stopped, when no
// connection is left; deciding both under one lock is what lets the next
// fanRegister start a fresh reader.
func (s *server) fanDeliver(b fanBatch) bool {
	f := &s.fan
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.conns) == 0 {
		f.running = false
		return false
	}
	for c := range f.conns {
		if !c.push(b) {
			delete(f.conns, c)
		}
	}
	return true
}

// fanStop ends the reader. On shutdown each connection ends on its own
// context; on a read failure every connection ends with it, as each would
// have on its own failed read before the fan-out.
func (s *server) fanStop(ctx context.Context, err error) {
	f := &s.fan
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running = false
	if ctx.Err() != nil {
		return
	}
	for c := range f.conns {
		c.fail(fmt.Errorf("read the event log: %w", err))
	}
	clear(f.conns)
}

// push queues b, or fails the connection when b would take it past
// streamConnBuffer. An empty batch is queued only into an empty queue: its
// after is what tells a connection that trails a freshly started reader to
// read the gap, and behind another batch it says nothing new. push is called
// under the fan-out lock, so the connection's handler has not returned and
// its response controller is still live.
func (c *streamConn) push(b fanBatch) bool {
	c.mu.Lock()
	full := c.size+len(b.events) > streamConnBuffer
	if !full && (len(b.events) > 0 || len(c.pending) == 0) {
		c.pending = append(c.pending, b)
		c.size += len(b.events)
	}
	c.mu.Unlock()
	if full {
		c.fail(errStreamOverflow)
		// A client that stopped reading leaves its handler blocked in a
		// write. The deadline unblocks it, after time to send the retry frame
		// to a client that is only slow.
		_ = c.rc.SetWriteDeadline(time.Now().Add(streamOverflowGrace))
		return false
	}
	c.signal()
	return true
}

func (c *streamConn) fail(err error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = err
	}
	c.mu.Unlock()
	c.signal()
}

func (c *streamConn) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// take empties the connection's queue.
func (c *streamConn) take() ([]fanBatch, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b := c.pending
	c.pending, c.size = nil, 0
	return b, c.err
}

func (c *streamConn) failed() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// streamOverflowGrace is how long an overflowed connection's handler may
// still write: the frame it is writing, then the retry frame.
const streamOverflowGrace = 5 * time.Second

// follow runs one connection on the fan-out from cursor until it ends, and
// counts how it ended. A connection starts by reading its own backlog, and
// does so again whenever a batch starts past its cursor (it registered after
// the reader read, the reader restarted, or send held an event back). Once a
// read reaches the head it follows the reader's batches, skipping what it has
// already seen.
//
// Every poll re-authenticates the subject (WL-RULE-1918): the reader's wake is
// the connection's tick, so a revoked subject ends the stream at the next
// poll.
func (s *server) follow(ctx context.Context, w http.ResponseWriter, r *http.Request, rc *http.ResponseController, stream string, cursor int64, send streamSend) {
	s.observeEventStreamOpen(stream)
	defer s.observeEventStreamClose(stream)
	c := &streamConn{rc: rc, wake: make(chan struct{}, 1)}
	s.fanRegister(c)
	defer s.fanUnregister(c)

	reason := s.followLoop(ctx, w, r, c, cursor, send)
	if reason == "overflow" {
		// Tell the client to come back: it resumes from its Last-Event-ID.
		if _, err := fmt.Fprintf(w, "retry: %d\n\n", streamPoll().Milliseconds()); err == nil {
			_ = rc.Flush()
		}
	}
	s.observeEventStreamClosed(stream, reason)
}

func (s *server) followLoop(ctx context.Context, w http.ResponseWriter, r *http.Request, c *streamConn, cursor int64, send streamSend) string {
	end := func(what string, err error) string {
		if errors.Is(err, errStreamWrite) {
			// The client went away, or the overflow deadline cut it off.
			if errors.Is(c.failed(), errStreamOverflow) {
				return "overflow"
			}
			return "client"
		}
		return s.streamEnd(ctx, what, err)
	}
	// deliver hands send the events past cursor and moves cursor over what
	// it consumed. held reports an event send stopped before.
	deliver := func(sub Subject, events []store.Event, attrs []model.EventAttribution) (wrote, held bool, err error) {
		i := 0
		for i < len(events) && events[i].ID <= cursor {
			i++
		}
		events, attrs = events[i:], attrs[i:]
		if len(events) == 0 {
			return false, false, nil
		}
		n, wrote, err := send(ctx, sub, events, attrs)
		if n > 0 {
			cursor = events[n-1].ID
		}
		return wrote, n < len(events), err
	}

	self := true
	lastWrite := time.Now()
	for {
		sub, err := s.reauthenticate(ctx, r)
		if err != nil {
			return end("re-authenticate", err)
		}
		batches, err := c.take()
		if err != nil {
			return end("follow the event log", err)
		}

		wrote, behind := false, false
		if !self {
			for _, b := range batches {
				if b.after > cursor {
					self, behind = true, true
					break
				}
				sent, held, err := deliver(sub, b.events, b.attrs)
				if err != nil {
					return end("deliver events", err)
				}
				wrote = wrote || sent
				if held {
					self = true
					break
				}
			}
		} else {
			// Batches queued while catching up are covered by this read.
			events, err := s.readLog(ctx, store.EventFilter{After: cursor, Limit: streamPageSize})
			if err != nil {
				return end("list events", err)
			}
			attrs, err := s.st.AttributeEvents(ctx, events)
			if err != nil {
				return end("attribute events", err)
			}
			sent, held, err := deliver(sub, events, attrs)
			if err != nil {
				return end("deliver events", err)
			}
			wrote = sent
			switch {
			case held:
			case len(events) == streamPageSize:
				behind = true
			default:
				self = false
			}
		}

		if wrote {
			lastWrite = time.Now()
		} else if time.Since(lastWrite) >= streamHeartbeat() {
			// An SSE comment: ignored by every client, but it keeps proxies
			// and idle timeouts from dropping a quiet stream silently.
			if _, err := w.Write([]byte(":\n\n")); err != nil {
				return end("heartbeat", streamWriteErr(err))
			}
			if err := c.rc.Flush(); err != nil {
				return end("heartbeat", streamWriteErr(err))
			}
			lastWrite = time.Now()
		}

		if behind {
			continue // read the gap or the backlog without waiting a tick
		}
		select {
		case <-ctx.Done():
			return end("wait", ctx.Err())
		case <-c.wake:
		}
	}
}

// streamHead returns the id of the newest event visible past the commit
// horizon, which a bare follow starts from. It pages the log rather than
// asking for MAX(id): one horizon-bounded query is the only way this package
// reads the log, and the alternative is a second predicate to keep in step
// with the first.
//
// The cost is one round trip per streamPageSize rows, paid by any client that
// supplies no cursor — which includes `lode event tail --follow` whenever its
// backlog page came back empty, since it derives its cursor from that page's
// last event. docs/follow-ups.md records the head query that would make it
// O(1).
func (s *server) streamHead(ctx context.Context, typ string) (int64, error) {
	var head int64
	for {
		events, err := s.readLog(ctx, store.EventFilter{After: head, Type: typ, Limit: streamPageSize})
		if err != nil {
			return 0, err
		}
		if len(events) == 0 {
			return head, nil
		}
		head = events[len(events)-1].ID
		if len(events) < streamPageSize {
			return head, nil
		}
	}
}

// streamEnd logs the end of a stream at the level it deserves and returns
// the close reason WL-REQ-111 counts: a client that hung up mid-query
// cancels the context, which surfaces as a query error and is the normal way
// a follow ends, not something to page anyone about.
func (s *server) streamEnd(ctx context.Context, what string, err error) string {
	switch {
	case s.bgCtx.Err() != nil:
		s.log.Debug("event stream closed by shutdown", "during", what)
		return "shutdown"
	case ctx.Err() != nil:
		s.log.Debug("event stream closed by client", "during", what)
		return "client"
	case errors.Is(err, errStreamRevoked):
		s.log.Info("event stream closed: subject no longer authorized")
		return "revoked"
	case errors.Is(err, errStreamOverflow):
		s.log.Info("event stream closed: client too slow, buffer full")
		return "overflow"
	}
	s.log.Error("event stream failed", "during", what, "err", err)
	return "error"
}

// errEncodeEvent distinguishes "this event cannot be rendered" from "the
// client went away mid-write". They look identical at the call site and mean
// opposite things: one is a server fault nobody would otherwise ever see, the
// other is how a follow normally ends.
var errEncodeEvent = errors.New("encode event")

// eventLineBreaks strips the three characters SSE treats as line terminators
// from a field value.
var eventLineBreaks = strings.NewReplacer("\r\n", "", "\r", "", "\n", "")

// writeEventFrame writes one SSE message. `id:` carries the event id so a
// reconnecting client can send it back as Last-Event-ID, and `event:` the
// event type so a browser can addEventListener on it; both are also inside
// the JSON, which is the form a non-browser client parses.
func writeEventFrame(w io.Writer, e store.Event, a model.EventAttribution) error {
	// The data is the projection GET /api/v1/events serves plus the event's
	// attribution (WL-REQ-1917), so a follower and a poller see the same
	// event object. Marshalling compacts the embedded payload and escapes any
	// newline inside it, so the data: line is safe by construction.
	data, err := json.Marshal(model.EventStreamFrame{Event: toEventJSON(e), Attribution: a})
	if err != nil {
		return fmt.Errorf("%w %d: %w", errEncodeEvent, e.ID, err)
	}
	// The type is not safe by construction: nothing validates it on the way
	// in (store.RecordEvent takes it as given), and internal/hooks/flux.go
	// builds one out of a webhook body's JSON strings, where a newline is
	// legal. Unstripped, a crafted type would close the event: line early and
	// let a webhook author write whole forged frames into an admin's stream.
	// Stripped rather than rejected: an event that reached the log is a fact,
	// and dropping it from a live follow would hide it exactly where someone
	// is watching for it.
	_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.ID, eventLineBreaks.Replace(e.Type), data)
	return err
}

// eventstreamRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var eventstreamRouteDocs = map[string]routeDoc{
	"GET /api/v1/events/stream": {
		summary:             "Follow the event log live over server-sent events; 429 past 8 open streams per actor",
		responseContentType: "text/event-stream",
		// Each frame's data: line is one EventStreamFrame.
		responses: map[int]any{http.StatusOK: model.EventStreamFrame{}},
		params:    model.EventStreamParams{},
	},
}
