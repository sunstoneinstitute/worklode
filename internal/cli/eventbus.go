package cli

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// EventBusSocket is the local event bus socket for serverURL (WL-REQ-1923):
// lode/eventbus-<server>.sock in the OS user's cache directory, where
// <server> is the first 8 hex digits of the SHA-256 of the URL. The bus keeps
// its lock file and event window beside it.
func EventBusSocket(serverURL string) (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(strings.TrimRight(serverURL, "/")))
	return filepath.Join(dir, "lode", "eventbus-"+hex.EncodeToString(sum[:])[:8]+".sock"), nil
}

// ErrEventBusClosed reports that the local event bus closed the connection.
// A follow is meant to last, so this is never success.
var ErrEventBusClosed = errors.New("event bus closed the connection")

const (
	busStartWait = 5 * time.Second // how long a started bus has to answer (WL-REQ-1922)
	busRetries   = 3               // starts per dial, and resubscribes after a release close
)

// EventBus is a client of the local event bus (WL-REQ-1922) on Socket.
// Release is the client's build version. Start starts a bus and returns a
// channel closed when it exits; StartEventBus is the real one.
type EventBus struct {
	Socket  string
	Release string
	Start   func() (<-chan struct{}, error)
}

// Follow subscribes with sub (WL-REQ-1923), sending b.Release, and calls fn
// once per event until ctx ends (ctx's error), fn fails (its error), or the
// bus closes the connection (ErrEventBusClosed).
//
// A bus of another release exits on seeing this client's subscription, after
// writing a close line that says so (model.EventBusClose). Only that close
// means "start a new bus": Follow subscribes again, up to busRetries times.
// Any other close may have skipped events, so it is ErrEventBusClosed; a
// subscription without after asks for new events only.
func (b EventBus) Follow(ctx context.Context, sub model.EventBusSubscription, fn func(model.EventStreamFrame) error) error {
	sub.Release = b.Release
	for attempt := 1; ; attempt++ {
		released, err := b.follow(ctx, sub, fn)
		if !errors.Is(err, ErrEventBusClosed) || !released || attempt == busRetries {
			return err
		}
		// Give the exiting bus time to unlink its socket and drop its lock.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * 100 * time.Millisecond):
		}
	}
}

func (b EventBus) follow(ctx context.Context, sub model.EventBusSubscription, fn func(model.EventStreamFrame) error) (released bool, err error) {
	conn, err := b.dial(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()

	line, err := json.Marshal(sub)
	if err != nil {
		return false, err
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, fmt.Errorf("%w: %v", ErrEventBusClosed, err)
	}
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 0, 64<<10), maxSSELine)
	for sc.Scan() {
		var c model.EventBusClose
		if json.Unmarshal(sc.Bytes(), &c) == nil && c.Close != "" {
			released = c.Close == model.EventBusCloseRelease
			continue
		}
		var f model.EventStreamFrame
		if err := json.Unmarshal(sc.Bytes(), &f); err != nil {
			return false, fmt.Errorf("decode event bus line %q: %w", sc.Bytes(), err)
		}
		if err := fn(f); err != nil {
			return false, err
		}
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err := sc.Err(); err != nil {
		return false, fmt.Errorf("%w: %v", ErrEventBusClosed, err)
	}
	return released, ErrEventBusClosed
}

// dial connects to the bus, starting one when nothing answers and retrying
// for busStartWait (WL-REQ-1922). A started bus that exits, such as one that
// lost the lock race to a bus still shutting down, is started again, up to
// busRetries times.
func (b EventBus) dial(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", b.Socket)
	if err == nil {
		return conn, nil
	}
	deadline := time.Now().Add(busStartWait)
	var exited <-chan struct{}
	for starts := 0; ; {
		if exited == nil && starts < busRetries {
			starts++
			if exited, err = b.Start(); err != nil {
				return nil, fmt.Errorf("start lode-eventbus: %w", err)
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-exited:
			exited = nil
		case <-time.After(50 * time.Millisecond):
		}
		if conn, err = d.DialContext(ctx, "unix", b.Socket); err == nil {
			return conn, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("no event bus answered on %s within %s: %w", b.Socket, busStartWait, err)
		}
	}
}

// StartEventBus starts lode-eventbus detached, in its own session, so it
// outlives this process. It prefers the binary beside the running
// executable, which is of the same release, and falls back to PATH.
func StartEventBus() (<-chan struct{}, error) {
	bin := "lode-eventbus"
	if self, err := os.Executable(); err == nil {
		sib := filepath.Join(filepath.Dir(self), bin)
		if _, err := os.Stat(sib); err == nil {
			bin = sib
		}
	}
	cmd := exec.Command(bin)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	return exited, nil
}
