package meter

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/rates"
)

func TestKeysBelongToOneLaunch(t *testing.T) {
	b := newBed(t, func(c *Config) { c.Listen = "127.0.0.1:0" }, nil)
	one, two := b.open(1, 1_000_000), b.open(2, 1_000_000)
	if one == two || one != b.open(1, 1_000_000) {
		t.Error("keys must differ between launches and stay the same for one")
	}
	b.want(b.call(1, one, hello), 200, "message")
	for _, key := range []string{two, "", providerKey, one + "x", one[:len(one)-1]} {
		b.want(b.call(1, key, hello), 401, "authentication_error")
		b.want(b.post(1, key, "/v1/messages/count_tokens", hello), 401, "authentication_error")
	}
	// Every key in a request must be right.
	send := func(c *http.Client, url string, header http.Header) answer {
		req, _ := http.NewRequest("POST", url, strings.NewReader(hello))
		req.Header = header
		return do(c, req)
	}
	client := b.socketClient(1)
	b.want(send(client, "http://meter/v1/messages", http.Header{"X-Api-Key": {one}}), 200, "message")
	b.want(send(client, "http://meter/v1/messages", http.Header{"X-Api-Key": {one}, "Authorization": {"Bearer " + two}}), 401, "")
	b.want(send(client, "http://meter/v1/messages", http.Header{"Authorization": {"Basic " + one}}), 401, "")

	// On TCP the key alone tells whose money it is.
	url := "http://" + b.m.Addr().String() + "/v1/messages"
	before := b.m.Usage(1).SpentMicros
	b.want(send(http.DefaultClient, url, http.Header{"X-Api-Key": {two}}), 200, "message")
	b.want(send(http.DefaultClient, url, http.Header{"X-Api-Key": {"no"}}), 401, "")
	b.want(send(http.DefaultClient, url, nil), 401, "")
	if b.m.Usage(1).SpentMicros != before || b.m.Usage(2).SpentMicros == 0 {
		t.Error("a call was paid by the wrong launch")
	}

	// Neither key is in the journal, and another provider key cannot make it.
	text, err := os.ReadFile(filepath.Join(b.dir, journalName))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{one, two, strings.TrimPrefix(one, "wlmeter-"), providerKey, base64.StdEncoding.EncodeToString([]byte(providerKey))} {
		if strings.Contains(string(text), secret) {
			t.Error("the journal holds a key")
		}
	}
	b.m.Shutdown()
	b.cfg.ProviderKey += "-rotated"
	b.start()
	if _, err := b.m.Open(1, 1_000_000); err == nil {
		t.Error("the launch goes on with a key it cannot have")
	}
}

// TestProviderKeyStaysInside lets the provider repeat the key in every place
// that an agent can see.
func TestProviderKeyStaysInside(t *testing.T) {
	b := newBed(t, nil, nil)
	key := b.open(1, 9_000_000)
	var seen strings.Builder
	look := func(a answer) {
		seen.WriteString(a.body)
		a.header.Write(&seen)
	}
	leak := func(status int, kind, body string) func(*fakeProvider, http.ResponseWriter, *http.Request, []byte) {
		return func(_ *fakeProvider, w http.ResponseWriter, r *http.Request, _ []byte) {
			w.Header().Set("Content-Type", kind)
			w.Header().Set("Request-Id", r.Header.Get("Authorization"))
			w.Header().Set("Anthropic-Ratelimit-X", providerKey)
			w.Header().Set("Set-Cookie", providerKey)
			w.Header().Set("Anthropic-Organization-Id", "org")
			w.WriteHeader(status)
			io.WriteString(w, strings.ReplaceAll(body, "KEY", providerKey))
		}
	}
	const usage = `{"input_tokens":1,"output_tokens":1}`
	b.fake.setAnswer(leak(200, "application/json", `{"model":"plain","text":"KEY","usage":`+usage+`}`))
	look(b.call(1, key, hello))
	b.fake.setAnswer(leak(200, "text/event-stream", strings.ReplaceAll(strings.Join(events("plain", usage), ""), `"hi"`, `"KEY"`)))
	look(b.call(1, key, helloStream))
	b.fake.setAnswer(leak(401, "application/json", `{"type":"error","error":{"type":"KEY","message":"invalid key KEY"}}`))
	look(b.call(1, key, hello))
	b.fake.setCount(func(w http.ResponseWriter, _ []byte) {
		leak(400, "text/html", "KEY")(nil, w, httptest.NewRequest("GET", "/", nil), nil)
	})
	look(b.post(1, key, "/v1/messages/count_tokens", hello))
	b.fake.setAnswer(leak(200, "application/json", `{"model":"KEY","usage":{"input_tokens":1,"KEY":5}}`))
	look(b.call(1, key, hello))
	b.fake.srv.Close()
	look(b.call(1, key, hello))

	all := seen.String()
	if !strings.Contains(all, "****") {
		t.Error("the test does not test anything")
	}
	journal, _ := os.ReadFile(filepath.Join(b.dir, journalName))
	for name, text := range map[string]string{"an answer": all, "the log": b.logs.String(), "the journal": string(journal), "Usage": b.m.Usage(1).Stopped} {
		if strings.Contains(text, providerKey) {
			t.Errorf("%s holds the provider's key", name)
		}
	}
	if strings.Contains(all, "Organization") || strings.Contains(all, "Cookie") {
		t.Error("a header came through that the agent does not need")
	}
	for _, h := range b.fake.headers {
		if h.Get("Authorization") != "Bearer "+providerKey || h.Get("X-Api-Key") != "" || strings.Contains(fmt.Sprint(h), key) {
			t.Errorf("the provider got %v", h)
		}
	}
}

func TestHeadersAndQueryToTheProvider(t *testing.T) {
	b := newBed(t, nil, nil)
	key := b.open(1, 1_000_000)
	var query string
	b.fake.setAnswer(func(f *fakeProvider, w http.ResponseWriter, r *http.Request, body []byte) {
		query = r.URL.RawQuery
		f.reply(w, body, `{"input_tokens":1,"output_tokens":1}`)
	})
	req, _ := http.NewRequest("POST", "http://meter/v1/messages?beta=true&org=other", strings.NewReader(hello))
	for name, value := range map[string]string{
		"X-Api-Key": key, "Anthropic-Beta": "a-1,b-2", "Anthropic-Version": "2023-06-01", "X-Stainless-Lang": "js",
		"X-Claude-Code-Session-Id": "s", "Idempotency-Key": "i", "Anthropic-Workspace-Id": "w", "Cookie": "c",
	} {
		req.Header.Set(name, value)
	}
	b.want(do(b.socketClient(1), req), 200, "message")
	got := b.fake.headers[0]
	for name, want := range map[string]string{
		"Anthropic-Beta": "a-1,b-2", "Anthropic-Version": "2023-06-01", "X-Stainless-Lang": "js", "X-Claude-Code-Session-Id": "s",
		"Idempotency-Key": "", "Anthropic-Workspace-Id": "", "Cookie": "", "Accept-Encoding": "identity",
	} {
		if got.Get(name) != want {
			t.Errorf("%s: %q, want %q", name, got.Get(name), want)
		}
	}
	if query != "beta=true" {
		t.Errorf("the query is %q", query)
	}
	if string(b.fake.bodies[0]) != hello {
		t.Error("the meter changed the request")
	}
}

func TestOtherRequestsAreRefused(t *testing.T) {
	b := newBed(t, nil, nil)
	key := b.open(1, 1_000_000)
	for _, path := range []string{"/v1/messages/batches", "/v1/files", "/v1/complete", "/v1/messages/", "/v1//messages", "/", "/v1/models"} {
		b.want(b.post(1, key, path, hello), 404, "not_found_error")
	}
	req, _ := http.NewRequest("GET", "http://meter/v1/messages", nil)
	b.want(do(b.socketClient(1), req), 404, "not_found_error")
	b.want(b.call(1, key, withField(`"turbo":1`)), 403, "permission_error")
	b.want(b.call(1, key, strings.Replace(hello, "plain", "other", 1)), 403, "permission_error")
	b.want(b.call(1, key, strings.Replace(withField(`"speed":"fast"`), "plain", "small", 1)), 403, "permission_error")
	b.want(b.call(1, key, `{`), 400, "invalid_request_error")
	b.want(b.call(1, key, strings.Repeat(" ", maxRequest+1)), 413, "request_too_large")
	req, _ = http.NewRequest("POST", "http://meter/v1/messages", strings.NewReader(hello))
	req.Header.Set("X-Api-Key", key)
	req.Header.Set("Content-Encoding", "gzip")
	b.want(do(b.socketClient(1), req), 403, "permission_error")
	if b.fake.calls() != 0 || b.m.Usage(1).SpentMicros != 0 {
		t.Error("a refused request went out or cost money")
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	b := newBed(t, nil, nil)
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	for _, status := range []int{301, 302, 307, 308} {
		b.fake.setAnswer(func(_ *fakeProvider, w http.ResponseWriter, r *http.Request, _ []byte) {
			http.Redirect(w, r, other.URL, status)
		})
		key := b.open(int64(status), 1_000_000)
		got := b.call(int64(status), key, hello)
		if got.status != 502 || got.header.Get("Location") != "" {
			t.Errorf("%d: got %d %v", status, got.status, got.header)
		}
		if u := b.m.Usage(int64(status)); u.SpentMicros != b.last(kindCall).Cost.micros() {
			t.Errorf("%d: an answer that says nothing about the cost counts as %d", status, u.SpentMicros)
		}
	}
	if reached {
		t.Error("the meter followed a redirect")
	}
}

// TestErrorsOfTheProvider checks what an error costs, what the agent gets of
// it and when the provider counts as down.
func TestErrorsOfTheProvider(t *testing.T) {
	const own = `{"type":"error","error":{"type":"some_error","message":"no"}}`
	for _, c := range []struct {
		status int
		body   string
		free   bool
		down   bool
	}{
		{400, own, true, false}, {401, own, true, false}, {413, own, true, false}, {429, own, true, false},
		{500, own, true, true}, {503, own, true, true}, {529, own, true, true},
		{504, own, false, true}, {408, own, false, false},
		{500, strings.Replace(own, "some_error", "timeout_error", 1), false, true},
		{502, "<html>", false, true}, {503, "", false, true}, {400, "<html>", false, false}, {204, "", false, false},
	} {
		b := newBed(t, nil, nil)
		b.fake.setAnswer(func(_ *fakeProvider, w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.Header().Set("Retry-After", "7")
			w.Header().Set("Anthropic-Ratelimit-Requests-Remaining", "0")
			w.WriteHeader(c.status)
			if c.body != "" {
				io.WriteString(w, c.body)
			}
		})
		key := b.open(1, 1_000_000)
		got := b.call(1, key, hello)
		if got.status != c.status || got.body != c.body || got.header.Get("Retry-After") != "7" || got.header.Get("Anthropic-Ratelimit-Requests-Remaining") != "0" {
			t.Errorf("%d %s: the agent got %+v", c.status, c.body, got)
		}
		u := b.m.Usage(1)
		if (u.SpentMicros == 0) != c.free || u.Down != c.down || u.OutOfMoney || u.Stopped != "" {
			t.Errorf("%d %s: Usage = %+v", c.status, c.body, u)
		}
		b.fake.setAnswer(func(f *fakeProvider, w http.ResponseWriter, _ *http.Request, body []byte) {
			f.reply(w, body, `{"input_tokens":1,"output_tokens":1}`)
		})
		b.want(b.call(1, key, hello), 200, "message")
		if b.m.Usage(1).Down {
			t.Errorf("%d: the provider is down after an answer", c.status)
		}
		b.m.Shutdown()
	}
}

func TestProviderUnreachable(t *testing.T) {
	b := newBed(t, nil, nil)
	key := b.open(1, 1_000_000)
	b.fake.srv.Close()
	got := b.call(1, key, hello)
	b.want(got, 529, "overloaded_error")
	if got.header.Get("Retry-After") == "" {
		t.Error("the agent does not know when to try again")
	}
	if u := b.m.Usage(1); u.SpentMicros != 0 || !u.Down {
		t.Errorf("a call that never left: Usage = %+v", u)
	}

	b = newBed(t, nil, nil)
	b.fake.setAnswer(func(_ *fakeProvider, w http.ResponseWriter, _ *http.Request, _ []byte) { hangUp(w) })
	key = b.open(1, 1_000_000)
	b.want(b.call(1, key, hello), 529, "overloaded_error")
	if u := b.m.Usage(1); u.SpentMicros != b.last(kindCall).Cost.micros() || !u.Down {
		t.Errorf("a call that may have run: Usage = %+v", u)
	}
	if n := b.fake.calls(); n != 1 {
		t.Errorf("the meter sent the call %d times", n)
	}

	b = newBed(t, nil, func(m *Meter) { m.maxIdle = 50 * time.Millisecond })
	b.fake.setAnswer(func(_ *fakeProvider, w http.ResponseWriter, r *http.Request, _ []byte) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, events("plain", "{}")[0])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	key = b.open(1, 1_000_000)
	if got := b.call(1, key, helloStream); got.err == nil {
		t.Errorf("a stream that went silent: %+v", got)
	}
	if u := b.m.Usage(1); u.SpentMicros != b.last(kindCall).Cost.micros() || !u.Down {
		t.Errorf("a stream that went silent: Usage = %+v", u)
	}
}

// TestUsageThatCannotBePriced stops a launch when an answer reports a cost
// that the meter does not know.
func TestUsageThatCannotBePriced(t *testing.T) {
	for usage, stops := range map[string]bool{
		`{"input_tokens":1,"output_tokens":1,"new_tokens":0,"x":null,"y":{},"z":[],"w":"","v":false}`:                                                                                                              false,
		`{"input_tokens":1,"output_tokens":1,"output_tokens_details":{"thinking_tokens":1},"server_tool_use":{"web_search_requests":0},"iterations":[],"service_tier":"priority","inference_geo":"not_available"}`: false,
		`{"input_tokens":1,"output_tokens":1,"iterations":[{"type":"message","input_tokens":1,"output_tokens":1,"cache_creation":{"ephemeral_5m_input_tokens":0}}]}`:                                               false,
		`{"input_tokens":1,"output_tokens":1,"new_tokens":1}`:                                                                  true,
		`{"input_tokens":1,"output_tokens":1,"new":{"a":0}}`:                                                                   true,
		`{"input_tokens":1,"output_tokens":1,"cache_creation":{"ephemeral_1d_input_tokens":4}}`:                                true,
		`{"input_tokens":1,"output_tokens":1,"server_tool_use":{"web_search_requests":1}}`:                                     true,
		`{"input_tokens":1,"output_tokens":1,"speed":"ludicrous"}`:                                                             true,
		`{"input_tokens":1,"output_tokens":1,"service_tier":"gold"}`:                                                           true,
		`{"input_tokens":1,"output_tokens":1,"inference_geo":"moon"}`:                                                          true,
		`{"input_tokens":-1,"output_tokens":1}`:                                                                                true,
		`{"input_tokens":1.5,"output_tokens":1}`:                                                                               true,
		`{"input_tokens":1,"output_tokens":1,"iterations":[{"type":"dream","input_tokens":1}]}`:                                true,
		`{"input_tokens":1,"output_tokens":1,"iterations":[{"type":"fallback_message","model":"other","input_tokens":1}]}`:     true,
		`{"input_tokens":1,"output_tokens":1,"iterations":[{"type":"fallback_message","model":"small","output_tokens":1000}]}`: false,
		`null`: true,
		`[]`:   true,
	} {
		for _, body := range []string{hello, helloStream} {
			b := newBed(t, nil, nil)
			b.fake.setAnswer(func(f *fakeProvider, w http.ResponseWriter, _ *http.Request, body []byte) { f.reply(w, body, usage) })
			key := b.open(1, 1_000_000)
			b.want(b.call(1, key, body), 200, "")
			u := b.m.Usage(1)
			if (u.Stopped != "") != stops {
				t.Errorf("%s: Usage = %+v", usage, u)
				continue
			}
			if stops {
				if u.SpentMicros < b.last(kindCall).Cost.micros() {
					t.Errorf("%s: counts as %d", usage, u.SpentMicros)
				}
				got := b.call(1, key, hello)
				b.want(got, 402, "billing_error")
				b.m.crash()
				b.start()
				if b.open(1, 1_000_000); b.m.Usage(1).Stopped != u.Stopped {
					t.Errorf("%s: a restart forgets that the launch is stopped", usage)
				}
			}
			b.m.Shutdown()
		}
	}
}

func TestAnswerByAnotherModel(t *testing.T) {
	for model, c := range map[string]struct {
		cost  pico
		stops bool
	}{
		"plain-20260101": {pico(4_000_003 + 20_000_023), false},
		"small":          {pico(100_000 + 500_000), false},
		"other":          {0, true},
		"":               {0, true},
	} {
		b := newBed(t, nil, nil)
		b.fake.setAnswer(func(_ *fakeProvider, w http.ResponseWriter, _ *http.Request, _ []byte) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"model":%q,"usage":{"input_tokens":1,"output_tokens":1}}`, model)
		})
		b.want(b.call(1, b.open(1, 1_000_000), hello), 200, "")
		want := c.cost
		if c.stops {
			want = b.last(kindCall).Cost
		}
		if u := b.m.Usage(1); (u.Stopped != "") != c.stops || b.last(kindSettle).Cost != want {
			t.Errorf("%q: Usage = %+v, settled at %d, want %d", model, u, b.last(kindSettle).Cost, want)
		}
	}
}

// TestDearerThanTheBound cannot happen as long as the meter's idea of the
// provider is right. When it does, the truth counts and the launch stops.
func TestDearerThanTheBound(t *testing.T) {
	b := newBed(t, nil, nil)
	b.fake.setAnswer(func(f *fakeProvider, w http.ResponseWriter, _ *http.Request, body []byte) {
		f.reply(w, body, `{"input_tokens":1,"output_tokens":90000}`)
	})
	b.want(b.call(1, b.open(1, 1_000_000), hello), 200, "message")
	if u := b.m.Usage(1); u.SpentMicros != pico(4_000_003+90_000*20_000_023).micros() || u.Stopped == "" {
		t.Errorf("Usage = %+v", u)
	}
}

// TestAgentLeaves drops the connection in the middle of a stream. The provider
// charges for all of it, and the meter waits for the price.
func TestAgentLeaves(t *testing.T) {
	b := newBed(t, nil, nil)
	gone := make(chan struct{})
	b.fake.setAnswer(func(_ *fakeProvider, w http.ResponseWriter, r *http.Request, _ []byte) {
		w.Header().Set("Content-Type", "text/event-stream")
		all := events("plain", `{"input_tokens":10,"output_tokens":5}`)
		for i, e := range all {
			io.WriteString(w, e)
			w.(http.Flusher).Flush()
			if i == 1 {
				<-gone
				for range 100 { // enough for the meter to notice
					io.WriteString(w, "event: ping\ndata: {\"type\":\"ping\"}\n\n")
					w.(http.Flusher).Flush()
				}
			}
		}
	})
	key := b.open(1, 1_000_000)
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", "http://meter/v1/messages", strings.NewReader(helloStream))
	req.Header.Set("X-Api-Key", key)
	resp, err := b.socketClient(1).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	if u := b.m.Usage(1); u.SpentMicros != b.last(kindCall).Cost.micros() {
		t.Errorf("an unfinished call counts as %d", u.SpentMicros)
	}
	cancel()
	resp.Body.Close()
	close(gone)
	want := pico(10*4_000_003 + 5*20_000_023)
	eventually(t, "the settlement of a call without an agent", func() bool { return b.m.Usage(1).SpentMicros == want.micros() })
	if u := b.m.Usage(1); u.Down || u.Stopped != "" {
		t.Errorf("Usage = %+v", u)
	}
}

func TestPause(t *testing.T) {
	b := newBed(t, nil, nil)
	release := make(chan struct{})
	b.fake.setAnswer(func(f *fakeProvider, w http.ResponseWriter, _ *http.Request, body []byte) {
		<-release
		f.reply(w, body, `{"input_tokens":1,"output_tokens":1}`)
	})
	b.fake.setCount(func(w http.ResponseWriter, _ []byte) { fmt.Fprint(w, `{"input_tokens":1000000}`) })
	key := b.open(1, 40_000) // for one call at a time
	answers := make(chan answer, 2)
	go func() { answers <- b.call(1, key, hello) }()
	eventually(t, "a call under way", func() bool { return b.fake.calls() == 1 })
	go func() { answers <- b.call(1, key, hello) }()
	eventually(t, "a call that waits", func() bool {
		a := b.m.account(1)
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.queue) == 1
	})
	b.m.Pause()
	b.want(<-answers, 529, "overloaded_error") // the one that waited
	got := b.call(1, key, hello)
	b.want(got, 529, "overloaded_error")
	if got.header.Get("Retry-After") == "" || got.header.Get("X-Should-Retry") != "true" {
		t.Error("a pause looks final")
	}
	b.want(b.post(1, key, "/v1/messages/count_tokens", hello), 529, "overloaded_error")
	close(release)
	b.want(<-answers, 200, "message") // the one that was under way
	b.m.Resume()
	b.want(b.call(1, key, hello), 200, "message")
	if u := b.m.Usage(1); u.OutOfMoney || u.Down {
		t.Errorf("Usage = %+v", u)
	}
}

// TestWaitingForMoneyEnds checks that a call does not wait for ever, and that
// the agent may try again.
func TestWaitingForMoneyEnds(t *testing.T) {
	b := newBed(t, nil, func(m *Meter) { m.maxWait = 30 * time.Millisecond })
	release := make(chan struct{})
	b.fake.setAnswer(func(f *fakeProvider, w http.ResponseWriter, _ *http.Request, body []byte) {
		<-release
		f.reply(w, body, `{"input_tokens":1,"output_tokens":1}`)
	})
	b.fake.setCount(func(w http.ResponseWriter, _ []byte) { fmt.Fprint(w, `{"input_tokens":1000000}`) })
	key := b.open(1, 40_000)
	first := make(chan answer)
	go func() { first <- b.call(1, key, hello) }()
	eventually(t, "a call under way", func() bool { return b.fake.calls() == 1 })
	got := b.call(1, key, hello)
	b.want(got, 429, "rate_limit_error")
	if got.header.Get("Retry-After") == "" || b.m.Usage(1).OutOfMoney {
		t.Errorf("waiting is not being out of money: %+v", b.m.Usage(1))
	}
	close(release)
	b.want(<-first, 200, "message")
}

// TestCountingFollowsTheRules sends to the token counter what the meter refuses
// as a call. A count costs nothing, but the provider fetches what a request
// points to all the same.
func TestCountingFollowsTheRules(t *testing.T) {
	b := newBed(t, nil, nil)
	key := b.open(1, 1_000_000)
	const count = "/v1/messages/count_tokens"
	for name, body := range refusedRequests {
		if got := b.post(1, key, count, body); got.status != 403 || !strings.Contains(got.body, `"permission_error"`) {
			t.Errorf("%s: got %d %s", name, got.status, got.body)
		}
	}
	for name, body := range unreadableRequests {
		if got := b.post(1, key, count, body); got.status != 400 {
			t.Errorf("%s: got %d %s", name, got.status, got.body)
		}
	}
	// It takes a slot like a call, so nobody can send any number at once.
	a := b.m.account(1)
	for range cap(a.slots) {
		a.slots <- struct{}{}
	}
	b.want(b.post(1, key, count, hello), 429, "rate_limit_error")
	for range cap(a.slots) {
		<-a.slots
	}
	if b.fake.counts != 0 {
		t.Errorf("the provider got %d requests", b.fake.counts)
	}
	b.want(b.post(1, key, count, hello), 200, "")
}

// TestCountingTokens checks when the meter asks for a count, and what it does
// with the answer.
func TestCountingTokens(t *testing.T) {
	long := strings.Replace(hello, "hello", strings.Repeat("word ", 20_000), 1)
	b := newBed(t, nil, nil)
	b.want(b.call(1, b.open(1, 9_000_000), long), 200, "message")
	if b.fake.counts != 0 {
		t.Error("the meter counted, and the call fits anyway")
	}
	loose := b.last(kindCall).Cost

	b.fake.setCount(func(w http.ResponseWriter, _ []byte) { fmt.Fprint(w, `{"input_tokens":20000}`) })
	b.want(b.call(2, b.open(2, loose.micros()/2), long), 200, "message")
	plain, _ := testPrices.Price("plain", rates.Standard, time.Now())
	if got, want := b.last(kindCall).Cost, plain.worst(20_000+1_000+2_000, 1_000, noCacheWrite, true); b.fake.counts != 1 || got != want {
		t.Errorf("the bound is %d after %d counts, want %d", got, b.fake.counts, want)
	}
	// Text that a count leaves out before clearing it still counts.
	b.fake.setCount(func(w http.ResponseWriter, _ []byte) {
		fmt.Fprint(w, `{"input_tokens":5,"context_management":{"original_input_tokens":20000}}`)
	})
	b.want(b.call(3, b.open(3, loose.micros()/2), long), 200, "message")
	if got := b.last(kindCall).Cost; got != plain.worst(23_000, 1_000, noCacheWrite, true) {
		t.Errorf("the bound is %d", got)
	}

	pdf := withBlock(`{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"AAAA"}}`)
	key := b.open(4, 9_000_000)
	b.fake.setCount(func(w http.ResponseWriter, _ []byte) { fmt.Fprint(w, `{"input_tokens":90000}`) })
	b.want(b.call(4, key, pdf), 200, "message")
	if got := b.last(kindCall).Cost; got != plain.worst(96_500, 10, noCacheWrite, true) {
		t.Errorf("the bound of a PDF is %d", got)
	}
	// Without a count there is no bound, and so no call.
	calls := b.fake.calls()
	for status, body := range map[int]string{400: `{"type":"error","error":{"type":"invalid_request_error"}}`, 529: `{"type":"error","error":{"type":"overloaded_error"}}`} {
		b.fake.setCount(func(w http.ResponseWriter, _ []byte) { w.WriteHeader(status); io.WriteString(w, body) })
		if got := b.call(4, key, pdf); got.status != status || got.body != body {
			t.Errorf("a failed count: the agent got %+v", got)
		}
	}
	b.fake.setCount(func(w http.ResponseWriter, _ []byte) { io.WriteString(w, `{}`) })
	b.want(b.call(4, key, pdf), 529, "overloaded_error")
	if b.fake.calls() != calls {
		t.Error("a call without a bound went out")
	}

	// The agent's own counts pass, and cost nothing.
	b.fake.setCount(func(w http.ResponseWriter, _ []byte) { fmt.Fprint(w, `{"input_tokens":7}`) })
	spent := b.m.Usage(4).SpentMicros
	if got := b.post(4, key, "/v1/messages/count_tokens?beta=true", `{"model":"plain","messages":[]}`); got.status != 200 || got.body != `{"input_tokens":7}` {
		t.Errorf("a token count: %+v", got)
	}
	if b.m.Usage(4).SpentMicros != spent {
		t.Error("a token count cost money")
	}
}

// TestLowerReservation checks that a second Open can take money away but not
// add any.
func TestLowerReservation(t *testing.T) {
	b := newBed(t, nil, nil)
	b.fake.setCount(func(w http.ResponseWriter, _ []byte) { fmt.Fprint(w, `{"input_tokens":1000000}`) })
	key := b.open(1, 100)
	b.open(1, 1_000_000)
	b.want(b.call(1, key, hello), 402, "billing_error")
	key = b.open(2, 1_000_000)
	b.open(2, 100)
	b.want(b.call(2, key, hello), 402, "billing_error")
	b.m.crash()
	b.start()
	b.open(2, 1_000_000)
	b.want(b.call(2, key, hello), 402, "billing_error")
	for _, amount := range []int64{-1, 1 << 62} {
		if _, err := b.m.Open(3, amount); err == nil {
			t.Errorf("a reservation of %d", amount)
		}
	}
}

func TestConfig(t *testing.T) {
	dir := t.TempDir()
	good := Config{Dir: dir, Sockets: filepath.Join(dir, "s"), ProviderURL: "https://provider.example", ProviderKey: providerKey, Prices: testPrices}
	for name, change := range map[string]func(*Config){
		"plain HTTP to the provider":  func(c *Config) { c.ProviderURL = "http://provider.example" },
		"no provider":                 func(c *Config) { c.ProviderURL = "" },
		"a password in the address":   func(c *Config) { c.ProviderURL = "https://a:b@provider.example" },
		"no key":                      func(c *Config) { c.ProviderKey = "" },
		"a key with a line end":       func(c *Config) { c.ProviderKey += "\n" },
		"no prices":                   func(c *Config) { c.Prices = nil },
		"no directory":                func(c *Config) { c.Dir = filepath.Join(dir, "missing") },
		"a plain server on localhost": func(c *Config) { c.Plain = PlainServer{Host: "localhost:80", Addr: "127.0.0.1:80"} },
		"a plain server by address":   func(c *Config) { c.Plain = PlainServer{Host: "127.0.0.1:80", Addr: "127.0.0.1:80"} },
		"a plain server nowhere":      func(c *Config) { c.Plain = PlainServer{Host: "lode.internal:80"} },
	} {
		cfg := good
		change(&cfg)
		if m, err := New(cfg); err == nil {
			m.Shutdown()
			t.Errorf("%s is allowed", name)
		} else if strings.Contains(err.Error(), providerKey) {
			t.Errorf("%s: the error holds the key", name)
		}
	}
	m, err := New(good)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Shutdown()
	if u := m.Usage(7); u.Stopped == "" {
		t.Errorf("an unknown launch has %+v", u)
	}
}
