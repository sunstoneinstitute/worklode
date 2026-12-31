package meter

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/rates"
)

const providerKey = "sk-provider-secret-0123456789"

// testPrices has one model per kind of price. The numbers are odd on purpose,
// so that a class priced at another one's rate shows.
var testPrices = PriceList{
	{Model: "plain", Speed: rates.Standard, Rates: rates.Rates{Input: 4_000_003, CacheWrite5m: 5_000_007, CacheWrite1h: 8_000_011, CacheRead: 200_017, Output: 20_000_023}},
	{Model: "plain", Speed: rates.Fast, Rates: rates.Rates{Input: 8_000_003, CacheWrite5m: 10_000_007, CacheWrite1h: 16_000_011, CacheRead: 400_017, Output: 40_000_023}},
	{Model: "small", Speed: rates.Standard, Rates: rates.Rates{Input: 100_000, CacheWrite5m: 125_000, CacheWrite1h: 200_000, CacheRead: 10_000, Output: 500_000},
		LongAbove: 100_000, Long: rates.Rates{Input: 500_000, CacheWrite5m: 625_000, CacheWrite1h: 1_000_000, CacheRead: 50_000, Output: 2_500_000}},
}

// fakeProvider stands in for the model provider and keeps its own account of
// what it would charge, with arithmetic of its own.
type fakeProvider struct {
	srv *httptest.Server

	mu       sync.Mutex
	charged  *big.Int // millionths of a micro
	messages int      // calls that arrived
	counts   int
	running  int
	peak     int
	headers  []http.Header
	bodies   [][]byte

	// answer handles a call to the model; count a token count.
	answer func(f *fakeProvider, w http.ResponseWriter, r *http.Request, body []byte)
	count  func(w http.ResponseWriter, body []byte)
}

func newFakeProvider(t *testing.T) *fakeProvider {
	f := &fakeProvider{charged: new(big.Int)}
	f.answer = func(f *fakeProvider, w http.ResponseWriter, r *http.Request, body []byte) {
		f.reply(w, body, `{"input_tokens":10,"output_tokens":5}`)
	}
	f.count = func(w http.ResponseWriter, body []byte) { fmt.Fprintf(w, `{"input_tokens":%d}`, len(body)/4) }
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return // half a request is no request, and costs nothing
		}
		f.mu.Lock()
		f.headers = append(f.headers, r.Header.Clone())
		f.bodies = append(f.bodies, body)
		counting := r.URL.Path == "/v1/messages/count_tokens"
		if counting {
			f.counts++
		} else {
			f.messages++
			f.running++
			f.peak = max(f.peak, f.running)
		}
		answer, count := f.answer, f.count
		f.mu.Unlock()
		if counting {
			count(w, body)
			return
		}
		defer func() { f.mu.Lock(); f.running--; f.mu.Unlock() }()
		answer(f, w, r, body)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// charge adds what the given tokens cost, class by class.
func (f *fakeProvider) charge(r rates.Rates, input, write5m, write1h, read, output int64, percent int64) {
	sum := new(big.Int)
	for _, p := range [][2]int64{{input, r.Input}, {write5m, r.CacheWrite5m}, {write1h, r.CacheWrite1h}, {read, r.CacheRead}, {output, r.Output}} {
		sum.Add(sum, new(big.Int).Mul(big.NewInt(p[0]), big.NewInt(p[1])))
	}
	sum.Mul(sum, big.NewInt(percent))
	sum.Div(sum, big.NewInt(100))
	f.mu.Lock()
	f.charged.Add(f.charged, sum)
	f.mu.Unlock()
}

func (f *fakeProvider) truth() *big.Int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return new(big.Int).Set(f.charged)
}

func (f *fakeProvider) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.messages
}

func (f *fakeProvider) setAnswer(answer func(f *fakeProvider, w http.ResponseWriter, r *http.Request, body []byte)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answer = answer
}

func (f *fakeProvider) setCount(count func(w http.ResponseWriter, body []byte)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count = count
}

type asked struct {
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
	Max    int64  `json:"max_tokens"`
}

func askedFor(body []byte) (a asked) {
	_ = json.Unmarshal(body, &a)
	return a
}

// reply answers with usage, as a stream when the request asks for one.
func (f *fakeProvider) reply(w http.ResponseWriter, body []byte, usage string) {
	a := askedFor(body)
	if !a.Stream {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"msg_1","type":"message","role":"assistant","model":%q,"content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":%s}`, a.Model, usage)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range events(a.Model, usage) {
		io.WriteString(w, e)
		w.(http.Flusher).Flush()
	}
}

// events is a whole stream, one element per event.
func events(model, usage string) []string {
	event := func(kind, data string) string { return "event: " + kind + "\ndata: " + data + "\n\n" }
	return []string{
		event("message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":%q,"content":[],"stop_reason":null,"usage":{"input_tokens":3,"output_tokens":1}}}`, model)),
		event("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`),
		event("ping", `{"type":"ping"}`),
		event("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`),
		event("content_block_stop", `{"type":"content_block_stop","index":0}`),
		event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":`+usage+`}`),
		event("message_stop", `{"type":"message_stop"}`),
	}
}

// hangUp cuts the connection without a word.
func hangUp(http.ResponseWriter) { panic(http.ErrAbortHandler) }

type bed struct {
	t    *testing.T
	m    *Meter
	fake *fakeProvider
	dir  string
	logs *safeBuffer
	cfg  Config
	tune func(*Meter)
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// newBed starts a meter in front of a fake provider. change may alter the
// configuration, and tune the meter's waiting times and network.
func newBed(t *testing.T, change func(*Config), tune func(*Meter)) *bed {
	t.Helper()
	// Not t.TempDir: a socket's path has to be short.
	dir, err := os.MkdirTemp("", "meter")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	b := &bed{t: t, fake: newFakeProvider(t), dir: dir, logs: &safeBuffer{}, tune: tune}
	b.cfg = Config{
		Dir: dir, Sockets: filepath.Join(dir, "s"),
		ProviderURL: b.fake.srv.URL, ProviderKey: providerKey, Prices: testPrices,
		Proxy: func(*http.Request) (*url.URL, error) { return nil, nil },
		Log:   slog.New(slog.NewTextHandler(b.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	if change != nil {
		change(&b.cfg)
	}
	b.start()
	t.Cleanup(func() { b.m.Shutdown() })
	return b
}

func (b *bed) start() {
	b.t.Helper()
	m, err := New(b.cfg)
	if err != nil {
		b.t.Fatal(err)
	}
	m.closeGrace = 100 * time.Millisecond
	if b.tune != nil {
		b.tune(m)
	}
	b.m = m
}

// open opens a launch and returns its key.
func (b *bed) open(agent, micros int64) string {
	b.t.Helper()
	key, err := b.m.Open(agent, micros)
	if err != nil {
		b.t.Fatal(err)
	}
	return key
}

// socketClient speaks to an agent's socket.
func (b *bed) socketClient(agent int64) *http.Client {
	path := filepath.Join(b.m.SocketDir(agent), SocketName)
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	b.t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

type answer struct {
	status int
	header http.Header
	body   string
	err    error // the answer broke off
}

func (b *bed) post(agent int64, key, path, body string) answer {
	b.t.Helper()
	req, err := http.NewRequest("POST", "http://meter"+path, strings.NewReader(body))
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Anthropic-Version", "2023-06-01")
	return do(b.socketClient(agent), req)
}

func do(c *http.Client, req *http.Request) answer {
	resp, err := c.Do(req)
	if err != nil {
		return answer{err: err}
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	return answer{resp.StatusCode, resp.Header, string(got), err}
}

func (b *bed) call(agent int64, key, body string) answer {
	b.t.Helper()
	return b.post(agent, key, "/v1/messages?beta=true", body)
}

const hello = `{"model":"plain","max_tokens":1000,"messages":[{"role":"user","content":"hello"}]}`

const helloStream = `{"model":"plain","max_tokens":1000,"stream":true,"messages":[{"role":"user","content":"hello"}]}`

// journal returns what is on disk.
func (b *bed) journal() []entry {
	b.t.Helper()
	f, err := os.Open(filepath.Join(b.dir, journalName))
	if err != nil {
		b.t.Fatal(err)
	}
	defer f.Close()
	entries, _, err := readJournal(f)
	if err != nil {
		b.t.Fatal(err)
	}
	return entries
}

// last returns the newest line of a kind.
func (b *bed) last(kind string) entry {
	b.t.Helper()
	list := b.journal()
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Kind == kind {
			return list[i]
		}
	}
	b.t.Fatalf("the journal has no %q line", kind)
	return entry{}
}

// holds checks the meter's rule for a launch.
func (b *bed) holds(agent int64) {
	b.t.Helper()
	a := b.m.account(agent)
	a.mu.Lock()
	defer a.mu.Unlock()
	var held pico
	for _, c := range a.calls {
		held += c.bound
	}
	if held != a.held {
		b.t.Fatalf("held is %d, and the unfinished calls come to %d", a.held, held)
	}
	if a.settled+a.held > a.reserved {
		b.t.Fatalf("settled %d + held %d > reserved %d", a.settled, a.held, a.reserved)
	}
	if a.settled+a.held > a.allowed {
		b.t.Fatalf("settled %d + held %d > allowed %d", a.settled, a.held, a.allowed)
	}
}

func (b *bed) want(got answer, status int, kind string) {
	b.t.Helper()
	if got.err != nil {
		b.t.Fatalf("the answer broke off: %v", got.err)
	}
	if got.status != status || kind != "" && !strings.Contains(got.body, `"type":"`+kind+`"`) {
		b.t.Fatalf("got %d %s, want %d with %q", got.status, got.body, status, kind)
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("never happened: %s", what)
}
