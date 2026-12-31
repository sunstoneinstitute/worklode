package meter

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestBrokenStreams cuts the provider's stream after every event, and in the
// middle of every event. Only a stream whose last event arrived has a known
// price; every other one counts in full.
func TestBrokenStreams(t *testing.T) {
	const usage = `{"input_tokens":10,"output_tokens":5}`
	all := events("plain", usage)
	real := pico(10*4_000_003 + 5*20_000_023)
	for i := range len(all) + 1 {
		for _, half := range []bool{false, true} {
			if i == len(all) && half {
				continue
			}
			t.Run(fmt.Sprintf("%d/%t", i, half), func(t *testing.T) {
				sent := strings.Join(all[:i], "")
				if half {
					sent += all[i][:len(all[i])/2]
				}
				b := newBed(t, nil, nil)
				b.fake.setAnswer(func(f *fakeProvider, w http.ResponseWriter, _ *http.Request, _ []byte) {
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(200)
					io.WriteString(w, sent)
					w.(http.Flusher).Flush()
					hangUp(w)
				})
				got := b.call(1, b.open(1, 1_000_000), helloStream)
				whole := i == len(all)
				if got.status != 200 || got.body != sent {
					t.Errorf("the agent got %d %q, the provider sent %q", got.status, got.body, sent)
				}
				if !whole && got.err == nil {
					t.Error("the agent cannot see that the stream broke")
				}
				want := b.last(kindCall).Cost
				if whole {
					want = real
				}
				if cost := b.last(kindSettle).Cost; cost != want {
					t.Errorf("settled at %d, want %d", cost, want)
				}
				if u := b.m.Usage(1); u.SpentMicros != want.micros() || u.Down == whole || u.Stopped != "" {
					t.Errorf("Usage = %+v", u)
				}
				// What nobody saw the end of is no confirmed cost, now or after
				// a restart.
				sure := int64(0)
				if whole {
					sure = int64(real) / picoPerMicro
				}
				if u := b.m.Usage(1); u.ConfirmedMicros != sure {
					t.Errorf("confirmed %d, want %d", u.ConfirmedMicros, sure)
				}
				b.m.crash()
				b.start()
				if u := b.m.Usage(1); u.ConfirmedMicros != sure || u.SpentMicros != want.micros() {
					t.Errorf("after a restart Usage = %+v, want %d confirmed", u, sure)
				}
			})
		}
	}
}

// TestCrashAtEveryByte runs a few calls, then plays a crash at every byte of
// the journal: a new meter opens what was written so far.
func TestCrashAtEveryByte(t *testing.T) {
	b := newBed(t, nil, nil)
	keys := []string{b.open(1, 1_000_000), b.open(2, 60_000)}
	b.call(1, keys[0], hello)
	b.call(1, keys[0], helloStream)
	b.fake.setAnswer(func(_ *fakeProvider, w http.ResponseWriter, _ *http.Request, _ []byte) { hangUp(w) })
	b.call(2, keys[1], hello)
	b.fake.setAnswer(func(f *fakeProvider, w http.ResponseWriter, _ *http.Request, body []byte) {
		f.reply(w, body, `{"input_tokens":10,"output_tokens":5}`)
	})
	b.call(2, keys[1], hello)
	b.call(2, keys[1], strings.Replace(hello, "1000", "100000", 1)) // refused
	b.call(1, keys[0], hello)
	if _, err := b.m.Close(1); err != nil {
		t.Fatal(err)
	}
	b.m.crash()
	whole, err := os.ReadFile(filepath.Join(b.dir, journalName))
	if err != nil {
		t.Fatal(err)
	}

	for cut := range len(whole) + 1 {
		dir := filepath.Join(b.dir, "x")
		os.RemoveAll(dir)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, journalName)
		if err := os.WriteFile(path, whole[:cut], 0o600); err != nil {
			t.Fatal(err)
		}
		// What the lines on disk say, worked out another way: a call counts in
		// full until its settlement is there.
		lines := bytes.Count(whole[:cut], []byte("\n"))
		type state struct {
			open, closed, short bool
			calls               map[int64]pico
		}
		want := map[int64]*state{1: {calls: map[int64]pico{}}, 2: {calls: map[int64]pico{}}}
		for _, e := range b.journal()[:lines] {
			s := want[e.Agent]
			switch e.Kind {
			case kindOpen:
				s.open = true
			case kindCall, kindSettle:
				s.calls[e.Call] = e.Cost
			case kindClose:
				s.closed = true
			case kindShort:
				s.short = true
			}
		}

		cfg := b.cfg
		cfg.Dir, cfg.Sockets = dir, filepath.Join(dir, "s")
		m, err := New(cfg)
		if err != nil {
			t.Fatalf("cut at %d: %v", cut, err)
		}
		for agent, s := range want {
			u := m.Usage(agent)
			if !s.open {
				if u.Stopped == "" {
					t.Fatalf("cut at %d: agent %d is known", cut, agent)
				}
				continue
			}
			var sum pico
			for _, cost := range s.calls {
				sum += cost
			}
			if u.SpentMicros != sum.micros() || u.OutOfMoney != s.short || u.LastCallAt.IsZero() != (len(s.calls) == 0) {
				t.Fatalf("cut at %d: agent %d has %+v, want %d", cut, agent, u, sum.micros())
			}
			key, err := m.Open(agent, 1_000_000)
			if s.closed {
				if err == nil {
					t.Fatalf("cut at %d: a closed launch opened again", cut)
				}
			} else if err != nil || key != keys[agent-1] {
				t.Fatalf("cut at %d: agent %d got the key %q, %v", cut, agent, key, err)
			}
		}
		if err := m.Shutdown(); err != nil {
			t.Fatal(err)
		}
		// The torn line is gone, and what came after it can be read.
		b2 := *b
		b2.dir = dir
		if n := len(b2.journal()); n < lines {
			t.Fatalf("cut at %d: %d lines are left of %d", cut, n, lines)
		}
	}
}

func TestDamagedJournal(t *testing.T) {
	good := `{"kind":"open","agent":1,"at":1,"reserved_micros":5,"nonce":"AAAA","key_sha256":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}` + "\n"
	call := `{"kind":"call","agent":1,"at":1,"call":1,"cost_pico":7}` + "\n"
	for name, c := range map[string]struct {
		text string
		ok   bool
	}{
		"empty":               {"", true},
		"whole":               {good + call, true},
		"a torn end":          {good + call[:20], true},
		"zeros at the end":    {good + call + strings.Repeat("\x00", 100), true},
		"a damaged middle":    {good + call[:20] + "\n" + call, false},
		"zeros in the middle": {good + strings.Repeat("\x00", 10) + "\n" + call, false},
		"no opening":          {call, false},
		"a call twice":        {good + call + call, false},
		"a stray settlement":  {good + `{"kind":"settle","agent":1,"at":0,"call":9}` + "\n" + call, false},
		"an unknown kind":     {good + `{"kind":"gift","agent":1,"at":0}` + "\n" + call, false},
		"an unknown field":    {good + `{"kind":"call","agent":1,"at":0,"call":1,"free":true}` + "\n" + call, false},
		"a negative cost":     {good + `{"kind":"call","agent":1,"at":0,"call":1,"cost_pico":-1}` + "\n", false},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, journalName), []byte(c.text), 0o600); err != nil {
			t.Fatal(err)
		}
		m, err := New(Config{Dir: dir, Sockets: filepath.Join(dir, "s"), ProviderURL: "https://provider.example", ProviderKey: providerKey, Prices: testPrices})
		if (err == nil) != c.ok {
			t.Errorf("%s: New = %v", name, err)
		}
		if err == nil {
			m.Shutdown()
		}
	}
}

// TestJournalComesFirst breaks the disk. No call may go out that the journal
// does not hold.
func TestJournalComesFirst(t *testing.T) {
	b := newBed(t, nil, nil)
	key := b.open(1, 1_000_000)
	b.m.journal.file.Close()
	b.want(b.call(1, key, hello), 500, "api_error")
	b.want(b.call(1, key, hello), 500, "api_error")
	if b.fake.calls() != 0 {
		t.Error("a call went out without its line in the journal")
	}
	if u := b.m.Usage(1); u.Stopped == "" || u.SpentMicros == 0 {
		t.Errorf("Usage = %+v", u)
	}
	if _, err := b.m.Open(2, 5); err == nil {
		t.Error("a launch opened without its line in the journal")
	}
	if _, err := b.m.Close(1); err == nil {
		t.Error("Close hides that the journal is broken")
	}
}

func TestOneMeterPerRun(t *testing.T) {
	b := newBed(t, nil, nil)
	if _, err := New(b.cfg); err == nil || !strings.Contains(err.Error(), "another meter") {
		t.Errorf("a second meter: %v", err)
	}
}

// TestCloseDuringCalls closes a launch while one call is about to end and one
// hangs.
func TestCloseDuringCalls(t *testing.T) {
	b := newBed(t, nil, func(m *Meter) { m.closeGrace = 300 * time.Millisecond })
	release := make(chan struct{})
	b.fake.setAnswer(func(f *fakeProvider, w http.ResponseWriter, r *http.Request, body []byte) {
		if askedFor(body).Max == 1000 {
			<-release
			f.reply(w, body, `{"input_tokens":10,"output_tokens":5}`)
			return
		}
		<-r.Context().Done()
	})
	key := b.open(1, 1_000_000)
	answers := make(chan answer, 2)
	go func() { answers <- b.call(1, key, hello) }()
	go func() { answers <- b.call(1, key, strings.Replace(hello, "1000", "999", 1)) }()
	eventually(t, "two calls under way", func() bool { return b.fake.calls() == 2 })
	time.AfterFunc(20*time.Millisecond, func() { close(release) })
	u, err := b.m.Close(1)
	if err != nil {
		t.Fatal(err)
	}
	var hung pico
	for _, e := range b.journal() {
		if e.Kind == kindCall {
			if hung == 0 || e.Cost < hung {
				hung = e.Cost // the call with the lower max_tokens
			}
		}
	}
	if want := (hung + 10*4_000_003 + 5*20_000_023).micros(); u.SpentMicros != want {
		t.Errorf("Close = %+v, want %d spent", u, want)
	}
	if u.Down {
		t.Error("a call that the meter cut says nothing about the provider")
	}
	<-answers
	<-answers
	if again, err := b.m.Close(1); err != nil || again != u {
		t.Errorf("a second Close = %+v, %v", again, err)
	}
	if got := b.call(1, key, hello); got.err == nil {
		t.Errorf("a call after Close: %+v", got)
	}
	if _, err := b.m.Open(1, 5); err == nil {
		t.Error("a closed launch opened again")
	}
	if _, err := b.m.Close(9); err != ErrUnknown {
		t.Errorf("closing an unknown launch: %v", err)
	}
	if err := b.m.Shutdown(); err != nil {
		t.Fatal(err)
	}
	b.start()
	if got, err := b.m.Close(1); err != nil || got.SpentMicros != u.SpentMicros {
		t.Errorf("Close after a restart = %+v, %v", got, err)
	}
}

// TestRestartKeepsTheDirectory checks what a mounted socket directory needs:
// the same directory with a new socket, and the modes that the sandbox's user
// needs and other users must not have.
func TestRestartKeepsTheDirectory(t *testing.T) {
	b := newBed(t, nil, nil)
	key := b.open(1, 1_000_000)
	dir := b.m.SocketDir(1)
	before, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]os.FileMode{b.cfg.Sockets: 0o700, dir: 0o755, filepath.Join(dir, SocketName): 0o666} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Errorf("%s: %v, %v, want %o", path, info.Mode(), err, mode)
		}
	}
	// A crash leaves the socket's file behind.
	stale, err := os.ReadFile(filepath.Join(b.dir, journalName))
	if err != nil || len(stale) == 0 {
		t.Fatal(err)
	}
	b.m.crash()
	if err := os.WriteFile(filepath.Join(dir, SocketName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b.start()
	if again := b.open(1, 1_000_000); again != key {
		t.Error("another key after a restart")
	}
	after, err := os.Stat(dir)
	if err != nil || !os.SameFile(before, after) {
		t.Errorf("the directory was replaced: %v", err)
	}
	b.want(b.call(1, key, hello), 200, "message")
}

// TestSocketsGroup lets the user of another Docker daemon pass the directory, and
// takes that back.
func TestSocketsGroup(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("only root is in every group")
	}
	b := newBed(t, nil, nil)
	for _, group := range []int{4711, 0} {
		b.m.crash()
		b.cfg.SocketsGroup = group
		b.start()
		info, err := os.Stat(b.cfg.Sockets)
		if err != nil {
			t.Fatal(err)
		}
		want := os.FileMode(0o700)
		if group != 0 {
			want = 0o710
			if got := info.Sys().(*syscall.Stat_t).Gid; got != uint32(group) {
				t.Errorf("the directory's group is %d, want %d", got, group)
			}
		}
		if info.Mode().Perm() != want {
			t.Errorf("group %d: the directory's mode is %o, want %o", group, info.Mode().Perm(), want)
		}
	}
}
