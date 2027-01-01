//go:build js && wasm && trypage

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"syscall/js"
	"time"
)

// backend is PGlite's one Postgres session, shared by every connection the
// server's pool opens. A connection holds it from the first message of a
// transaction to that transaction's end, so transactions run one at a time.
//
// Some handlers read through the pool while their own request holds a
// transaction. With one session that read would wait for a transaction that
// waits for it, so once the holder has been idle for borrowAfter the read runs
// inside the holder's transaction, under a savepoint. On a real server the
// read would not see that transaction's writes; here it does.
type backend struct {
	exec js.Value // trypageDB.exec(Uint8Array) => Uint8Array, synchronous

	mu     sync.Mutex
	owner  *pageConn     // the connection with an open transaction
	active time.Time     // when owner last ran a statement
	freed  chan struct{} // closed when owner lets go
}

const borrowAfter = 25 * time.Millisecond

func newBackend(db js.Value) *backend { return &backend{exec: db.Get("exec")} }

func (b *backend) dial(context.Context, string, string) (net.Conn, error) {
	return &pageConn{b: b, wake: make(chan struct{}, 1), done: make(chan struct{})}, nil
}

// run executes one batch of protocol messages for c and returns the answer.
func (b *backend) run(c *pageConn, msg []byte) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.owner != nil && b.owner != c {
		if time.Since(b.active) >= borrowAfter && !beginsTx(msg) {
			return b.borrow(msg)
		}
		if b.freed == nil {
			b.freed = make(chan struct{})
		}
		freed := b.freed
		b.mu.Unlock()
		select {
		case <-freed:
		case <-c.done:
			b.mu.Lock()
			return nil, net.ErrClosed
		case <-time.After(borrowAfter):
		}
		b.mu.Lock()
	}
	out, err := b.send(msg)
	if err != nil {
		return nil, err
	}
	switch txStatus(out, 0) {
	case 'I':
		b.release()
	case 'T', 'E':
		b.owner, b.active = c, time.Now()
	}
	return out, nil
}

// borrow runs msg inside the owner's transaction. The savepoint keeps a
// failing statement from ending that transaction.
func (b *backend) borrow(msg []byte) ([]byte, error) {
	if _, err := b.send(query("SAVEPOINT trypage")); err != nil {
		return nil, err
	}
	out, err := b.send(msg)
	if err != nil {
		return nil, err
	}
	end := "RELEASE trypage"
	if txStatus(out, 'I') == 'E' { // and tell the borrower it has no transaction
		end = "ROLLBACK TO trypage; RELEASE trypage"
	}
	_, err = b.send(query(end))
	return out, err
}

func (b *backend) send(msg []byte) ([]byte, error) {
	res := b.exec.Invoke(toJS(msg))
	if res.Type() != js.TypeObject {
		return nil, errors.New("trypage: the database gave no answer")
	}
	out := make([]byte, res.Get("byteLength").Int())
	js.CopyBytesToGo(out, res)
	return out, nil
}

func (b *backend) release() {
	b.owner = nil
	if b.freed != nil {
		close(b.freed)
		b.freed = nil
	}
}

// close rolls back what c left open.
func (b *backend) close(c *pageConn) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.owner == c {
		_, _ = b.send(query("ROLLBACK")) // nobody is left to tell
		b.release()
	}
}

// txStatus returns the transaction status of out's last ReadyForQuery, or 0
// when it has none. A non-zero as replaces the status in every one.
func txStatus(out []byte, as byte) byte {
	var st byte
	for len(out) >= 5 {
		n := 1 + int(binary.BigEndian.Uint32(out[1:]))
		if n > len(out) {
			break
		}
		if out[0] == 'Z' {
			st = out[5]
			if as != 0 {
				out[5] = as
			}
		}
		out = out[n:]
	}
	return st
}

// beginsTx reports whether msg is the simple query pgx opens a transaction with.
func beginsTx(msg []byte) bool {
	return len(msg) > 10 && msg[0] == 'Q' && bytes.EqualFold(msg[5:10], []byte("begin"))
}

func query(sql string) []byte { return message('Q', []byte(sql+"\x00")) }

func message(typ byte, body []byte) []byte {
	m := make([]byte, 5, 5+len(body))
	m[0] = typ
	binary.BigEndian.PutUint32(m[1:], uint32(4+len(body)))
	return append(m, body...)
}

// pageConn is a net.Conn that speaks the Postgres wire protocol to backend.
type pageConn struct {
	b *backend

	mu       sync.Mutex
	in       []byte // bytes written, not yet a whole batch
	batch    []byte // whole messages, up to the next one that asks for an answer
	started  bool
	out      bytes.Buffer
	err      error
	deadline time.Time
	wake     chan struct{}
	done     chan struct{}
	closed   sync.Once
	queue    [][]byte
	running  bool
}

func (c *pageConn) notify() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *pageConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return 0, c.err
	}
	c.in = append(c.in, p...)
	for {
		if !c.started {
			if len(c.in) < 4 || len(c.in) < int(binary.BigEndian.Uint32(c.in)) {
				break
			}
			c.in = c.in[binary.BigEndian.Uint32(c.in):]
			c.started = true
			c.out.Write(greeting())
			c.notify()
			continue
		}
		if len(c.in) < 5 {
			break
		}
		n := 1 + int(binary.BigEndian.Uint32(c.in[1:]))
		if len(c.in) < n {
			break
		}
		typ := c.in[0]
		if typ == 'X' { // Terminate: the database outlives the connection
			c.in = nil
			break
		}
		c.batch = append(c.batch, c.in[:n]...)
		c.in = c.in[n:]
		if typ == 'S' || typ == 'Q' || typ == 'H' { // Sync, Query, Flush
			c.queue = append(c.queue, c.batch)
			c.batch = nil
		}
	}
	if len(c.queue) > 0 && !c.running {
		c.running = true
		go c.drain()
	}
	return len(p), nil
}

// drain runs queued batches in order, outside the caller of Write.
func (c *pageConn) drain() {
	for {
		c.mu.Lock()
		if len(c.queue) == 0 || c.err != nil {
			c.running = false
			c.mu.Unlock()
			return
		}
		msg := c.queue[0]
		c.queue = c.queue[1:]
		c.mu.Unlock()
		out, err := c.b.run(c, msg)
		c.mu.Lock()
		c.out.Write(out)
		if err != nil {
			c.err = err
		}
		c.mu.Unlock()
		c.notify()
	}
}

func (c *pageConn) Read(p []byte) (int, error) {
	for {
		c.mu.Lock()
		if c.out.Len() > 0 {
			n, err := c.out.Read(p)
			c.mu.Unlock()
			return n, err
		}
		if c.err != nil {
			defer c.mu.Unlock()
			return 0, c.err
		}
		deadline := c.deadline
		c.mu.Unlock()
		var timeout <-chan time.Time
		if !deadline.IsZero() {
			d := time.Until(deadline)
			if d <= 0 {
				return 0, os.ErrDeadlineExceeded
			}
			timeout = time.After(d)
		}
		select {
		case <-c.wake:
		case <-timeout:
		case <-c.done:
			return 0, io.EOF
		}
	}
}

func (c *pageConn) Close() error {
	c.closed.Do(func() {
		close(c.done)
		c.mu.Lock()
		c.err = net.ErrClosed
		c.mu.Unlock()
		c.b.close(c)
	})
	return nil
}

func (c *pageConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	c.notify()
	return nil
}
func (c *pageConn) SetDeadline(t time.Time) error    { return c.SetReadDeadline(t) }
func (c *pageConn) SetWriteDeadline(time.Time) error { return nil }
func (c *pageConn) LocalAddr() net.Addr              { return pageAddr{} }
func (c *pageConn) RemoteAddr() net.Addr             { return pageAddr{} }

type pageAddr struct{}

func (pageAddr) Network() string { return "page" }
func (pageAddr) String() string  { return "page" }

// greeting answers a StartupMessage. PGlite's session is already open, so
// there is nobody to log in: this says so and names the settings pgx reads.
func greeting() []byte {
	var out []byte
	out = append(out, message('R', []byte{0, 0, 0, 0})...)
	for _, kv := range [][2]string{
		{"server_version", "17.0"}, {"server_encoding", "UTF8"}, {"client_encoding", "UTF8"},
		{"DateStyle", "ISO, MDY"}, {"integer_datetimes", "on"}, {"standard_conforming_strings", "on"},
		{"TimeZone", "UTC"},
	} {
		out = append(out, message('S', []byte(kv[0]+"\x00"+kv[1]+"\x00"))...)
	}
	out = append(out, message('K', make([]byte, 8))...)
	return append(out, message('Z', []byte{'I'})...)
}
