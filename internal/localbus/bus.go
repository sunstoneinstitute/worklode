// Package localbus is the local event bus, lode-eventbus (WL-REQ-1922,
// WL-REQ-1923): one event stream per OS user, machine and server, shared
// with local clients over a Unix socket.
//
// The bus relays only what the server's stream already sent over the
// actor's own token. The socket directory is 0700 and the socket and event
// window 0600, so no other OS user can read what the bus holds.
package localbus

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Config is one bus's settings. Socket is the socket path; the lock file
// (.lock) and the event window (.events) sit beside it.
type Config struct {
	Client  *cli.Client
	Socket  string
	Window  time.Duration // events older than this are dropped from the file
	Idle    time.Duration // exit this long after the last client leaves
	Release string        // this bus's build version
	Log     *slog.Logger
}

// ErrLocked reports that another bus holds the lock, so this one exits and
// its client connects to the winner (WL-REQ-1922).
var ErrLocked = errors.New("another event bus holds the lock")

const (
	clientBuffer   = 256 // events a client may have waiting (WL-REQ-1923)
	minBackoff     = time.Second
	maxBackoff     = 60 * time.Second
	maxLine        = 4 << 20 // one window line; matches the client's SSE bound
	subscribeLimit = 10 * time.Second
)

// pruneInterval is how often the window file drops expired events.
// ponytail: the file can hold up to Window plus this; prune on append if that matters.
var pruneInterval = time.Hour

type bus struct {
	cfg        Config
	windowPath string
	stop       context.CancelFunc

	mu   sync.Mutex
	file *os.File // append handle on the window
	// The window file holds every event the stream sent with an id in
	// (base, head]. base < 0 means no event has arrived yet, so the file
	// covers nothing and any replay is filled from the server.
	base, head int64
	clients    map[*client]struct{}
	idle       *time.Timer
	closed     bool
}

type client struct {
	conn net.Conn
	live chan model.EventStreamFrame
	done chan struct{}
	once sync.Once
}

func (c *client) drop() {
	c.once.Do(func() {
		close(c.done)
		c.conn.Close()
	})
}

// Run takes the lock, serves the socket and follows the event stream until
// ctx ends, the bus has been idle for cfg.Idle, or a client of another
// release asks it to exit. It returns ErrLocked when another bus runs.
func Run(ctx context.Context, cfg Config) error {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	dir := filepath.Dir(cfg.Socket)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	stem := strings.TrimSuffix(cfg.Socket, ".sock")
	lock, err := os.OpenFile(stem+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	// Closing the lock releases it. It is deferred first so it runs last,
	// after the socket is gone, so a new bus never loses its fresh socket
	// to this one's cleanup.
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return ErrLocked
		}
		return fmt.Errorf("lock %s: %w", lock.Name(), err)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	b := &bus{cfg: cfg, windowPath: stem + ".events", stop: cancel, clients: map[*client]struct{}{}}
	if err := b.compact(); err != nil {
		return fmt.Errorf("load event window: %w", err)
	}
	defer b.file.Close()

	_ = os.Remove(cfg.Socket) // a crashed bus's socket; the lock says nobody serves it
	ln, err := net.Listen("unix", cfg.Socket)
	if err != nil {
		return err
	}
	defer ln.Close() // unlinks the socket
	if err := os.Chmod(cfg.Socket, 0o600); err != nil {
		return err
	}

	b.idle = time.AfterFunc(cfg.Idle, cancel)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); b.upstream(ctx) }()
	go func() { defer wg.Done(); b.pruneLoop(ctx) }()
	go func() { <-ctx.Done(); ln.Close() }()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() == nil {
				cfg.Log.Error("accept", "err", err)
				cancel()
			}
			break
		}
		go b.serve(ctx, conn)
	}

	b.mu.Lock()
	b.closed = true
	b.idle.Stop()
	for c := range b.clients {
		c.drop()
	}
	b.mu.Unlock()
	wg.Wait()
	return nil
}

// upstream follows the event stream with no filter, resuming after the
// newest event with Last-Event-ID and backing off from 1 to 60 seconds
// between attempts (WL-REQ-1922).
func (b *bus) upstream(ctx context.Context) {
	backoff := minBackoff
	for {
		b.mu.Lock()
		resume, from := b.base >= 0, b.head
		b.mu.Unlock()
		got := false
		fn := func(f model.EventStreamFrame) error {
			got = true
			b.publish(f)
			return nil
		}
		var err error
		if resume {
			err = b.cfg.Client.ResumeEvents(ctx, model.EventStreamParams{}, from, fn)
		} else {
			err = b.cfg.Client.StreamEvents(ctx, model.EventStreamParams{}, fn)
		}
		if ctx.Err() != nil {
			return
		}
		if got {
			backoff = minBackoff
		}
		b.cfg.Log.Warn("event stream dropped", "err", err, "retry_in", backoff)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// publish appends one streamed event to the window and hands it to every
// client, closing any whose buffer is full.
func (b *bus) publish(f model.EventStreamFrame) {
	line, err := json.Marshal(f)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err == nil {
		_, err = b.file.Write(append(line, '\n'))
	}
	if err != nil {
		// The file no longer covers what came before this event, so a
		// replay that reaches back past it is filled from the server.
		b.cfg.Log.Error("append to event window", "err", err)
		b.base = f.ID
	} else if b.base < 0 {
		b.base = f.ID - 1
	}
	b.head = f.ID
	for c := range b.clients {
		select {
		case c.live <- f:
		default:
			b.cfg.Log.Info("closed a client whose buffer filled")
			b.removeLocked(c)
		}
	}
}

func (b *bus) pruneLoop(ctx context.Context) {
	t := time.NewTicker(pruneInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			b.mu.Lock()
			if err := b.compact(); err != nil {
				b.cfg.Log.Error("prune event window", "err", err)
			}
			b.mu.Unlock()
		}
	}
}

// compact drops the window's events older than cfg.Window and rewrites the
// file. The first call, from Run, also sets base and head from it, which is
// what resumes the stream after the file's newest event. Later calls hold mu.
func (b *bus) compact() error {
	frames, err := readWindow(b.windowPath)
	if err != nil {
		return err
	}
	if b.file == nil {
		b.base, b.head = -1, 0
		if n := len(frames); n > 0 {
			b.base, b.head = frames[0].ID-1, frames[n-1].ID
		}
	}
	cutoff := time.Now().Add(-b.cfg.Window)
	i := 0
	for ; i < len(frames) && frames[i].ReceivedAt.Before(cutoff); i++ {
		b.base = frames[i].ID
	}
	if b.file != nil && i == 0 {
		return nil
	}
	tmp := b.windowPath + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(out)
	enc := json.NewEncoder(w)
	for _, f := range frames[i:] {
		if err := enc.Encode(f); err != nil {
			out.Close()
			return err
		}
	}
	if err := w.Flush(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, b.windowPath); err != nil {
		return err
	}
	file, err := os.OpenFile(b.windowPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if b.file != nil {
		b.file.Close()
	}
	b.file = file
	return nil
}

// readWindow reads the window file's events in order. A missing file is an
// empty window; a line that does not parse, such as one cut short by a
// crash, is skipped.
func readWindow(path string) ([]model.EventStreamFrame, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var frames []model.EventStreamFrame
	err = scanWindow(f, func(fr model.EventStreamFrame) error {
		frames = append(frames, fr)
		return nil
	})
	return frames, err
}

func scanWindow(r io.Reader, fn func(model.EventStreamFrame) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxLine)
	for sc.Scan() {
		var fr model.EventStreamFrame
		if json.Unmarshal(sc.Bytes(), &fr) != nil {
			continue
		}
		if err := fn(fr); err != nil {
			return err
		}
	}
	return sc.Err()
}

// serve reads one client's subscription line and writes the matching events
// as NDJSON: the replay its after asks for, then live events.
func (b *bus) serve(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(subscribeLimit))
	br := bufio.NewReader(conn)
	line, err := br.ReadBytes('\n')
	if err != nil && (!errors.Is(err, io.EOF) || len(line) == 0) {
		return
	}
	var sub model.EventBusSubscription
	if err := json.Unmarshal(line, &sub); err != nil {
		b.cfg.Log.Info("bad subscription", "err", err)
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	err = nil
	if sub.Release != "" && sub.Release != b.cfg.Release {
		b.cfg.Log.Info("exiting for a client of another release", "release", sub.Release)
		// Tell the client why, so it knows to subscribe again (WL-REQ-1923).
		_ = json.NewEncoder(conn).Encode(model.EventBusClose{Close: model.EventBusCloseRelease})
		b.stop()
		return
	}

	c, base, head, window, err := b.register(conn)
	if err != nil {
		return
	}
	defer b.remove(c)
	// The client sends nothing after its subscription; its EOF is how the
	// bus learns it left.
	go func() { _, _ = io.Copy(io.Discard, br); c.drop() }()

	enc := json.NewEncoder(conn)
	last := int64(-1)
	// send writes f when it matches and comes after everything already sent:
	// the backfill, the file and the live buffer overlap at their edges.
	send := func(f model.EventStreamFrame) error {
		if f.ID <= last {
			return nil
		}
		last = f.ID
		if (sub.Type != "" && f.Type != sub.Type) || !f.Attribution.AttributedTo(sub.Project, sub.Task) {
			return nil
		}
		return enc.Encode(f)
	}
	if sub.After != nil {
		last = *sub.After
		if base < 0 || last < base {
			if err = b.backfill(ctx, sub, base, send); err != nil {
				b.cfg.Log.Warn("backfill", "err", err)
			}
		}
		if err == nil && window != nil {
			err = scanWindow(window, func(f model.EventStreamFrame) error {
				if f.ID > head {
					return errStopScan
				}
				return send(f)
			})
		}
	}
	if window != nil {
		window.Close()
	}
	if err != nil && !errors.Is(err, errStopScan) {
		return
	}
	for {
		select {
		case f := <-c.live:
			if send(f) != nil {
				return
			}
		case <-c.done:
			return
		case <-ctx.Done():
			return
		}
	}
}

var errStopScan = errors.New("stop scan")

// register adds a client and opens the window file for its replay. Both
// happen under mu, so the file holds every event up to head and the live
// buffer gets every event after it.
func (b *bus) register(conn net.Conn) (*client, int64, int64, *os.File, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, 0, 0, nil, errors.New("bus closed")
	}
	window, err := os.Open(b.windowPath)
	if err != nil {
		return nil, 0, 0, nil, err
	}
	c := &client{conn: conn, live: make(chan model.EventStreamFrame, clientBuffer), done: make(chan struct{})}
	b.clients[c] = struct{}{}
	b.idle.Stop()
	return c, b.base, b.head, window, nil
}

func (b *bus) remove(c *client) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.removeLocked(c)
}

func (b *bus) removeLocked(c *client) {
	c.drop()
	if _, ok := b.clients[c]; !ok {
		return
	}
	delete(b.clients, c)
	if len(b.clients) == 0 && !b.closed {
		b.idle.Reset(b.cfg.Idle)
	}
}

// backfill sends the events after sub.After that the window file does not
// hold, read from GET /api/v1/events and paged on next_after up to base
// (WL-REQ-1921). With no base yet it reads to the commit horizon.
func (b *bus) backfill(ctx context.Context, sub model.EventBusSubscription, base int64, send func(model.EventStreamFrame) error) error {
	cur := *sub.After
	for {
		resp, _, err := b.cfg.Client.ListEvents(ctx, model.EventListParams{Type: sub.Type, After: cur})
		if err != nil {
			return err
		}
		for i, e := range resp.Events {
			if base >= 0 && e.ID > base {
				return nil
			}
			f := model.EventStreamFrame{Event: e}
			if i < len(resp.Attributions) {
				f.Attribution = resp.Attributions[i]
			}
			if err := send(f); err != nil {
				return err
			}
		}
		if resp.NextAfter == 0 || (base >= 0 && resp.NextAfter >= base) {
			return nil
		}
		cur = resp.NextAfter
	}
}
