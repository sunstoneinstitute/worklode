package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// fakeBus serves the n-th connection (from 1) with reply and returns the
// socket and the connection count.
func fakeBus(t *testing.T, reply func(n int32, c net.Conn)) (string, *atomic.Int32) {
	dir, err := os.MkdirTemp("", "fb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "b.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var conns atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			n := conns.Add(1)
			go func() {
				_, _ = bufio.NewReader(c).ReadBytes('\n') // the subscription, as the real bus reads it first
				reply(n, c)
			}()
		}
	}()
	return sock, &conns
}

func TestFollowRetriesReleaseClose(t *testing.T) {
	sock, conns := fakeBus(t, func(n int32, c net.Conn) {
		if n == 1 {
			json.NewEncoder(c).Encode(model.EventBusClose{Close: model.EventBusCloseRelease})
			c.Close()
			return
		}
		json.NewEncoder(c).Encode(model.EventStreamFrame{Event: model.Event{ID: 7}})
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan int64, 1)
	err := EventBus{Socket: sock, Release: "v1"}.Follow(ctx, model.EventBusSubscription{}, func(f model.EventStreamFrame) error {
		got <- f.ID
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Follow = %v, want the cancel after the event", err)
	}
	if id := <-got; id != 7 || conns.Load() != 2 {
		t.Fatalf("event %d over %d connections, want 7 over 2", id, conns.Load())
	}
}

func TestFollowDoesNotRetryPlainClose(t *testing.T) {
	sock, conns := fakeBus(t, func(_ int32, c net.Conn) { c.Close() })
	done := make(chan error, 1)
	go func() {
		done <- EventBus{Socket: sock, Release: "v1"}.Follow(context.Background(), model.EventBusSubscription{}, func(model.EventStreamFrame) error { return nil })
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrEventBusClosed) {
			t.Fatalf("Follow = %v, want ErrEventBusClosed", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Follow did not return")
	}
	if n := conns.Load(); n != 1 {
		t.Fatalf("connections = %d, want 1 (no resubscribe)", n)
	}
}
