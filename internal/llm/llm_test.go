package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/automations"
)

const (
	testKey = "sk-secret-key"
	prompt  = "PRIVATE TASK BODY"
)

func newClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &Client{URL: srv.URL + "/v1/chat/completions?token=" + testKey, Key: testKey, Model: "some-model", Metrics: NewMetrics(prometheus.NewRegistry())}
}

// wantCalls checks the counters, naming every outcome that is not zero, and
// how many requests the histogram holds.
func wantCalls(t *testing.T, m *Metrics, requests uint64, want map[string]float64) {
	t.Helper()
	for _, o := range []string{CallMatch, CallNoMatch, CallChoice, CallNoChoice, CallTimeout, CallError, CallUnparseable, CallUnconfigured, CallBudget, CallCooldown} {
		if got := testutil.ToFloat64(m.calls.WithLabelValues(o)); got != want[o] {
			t.Errorf("calls{%s} = %v, want %v", o, got, want[o])
		}
	}
	reg := prometheus.NewRegistry()
	reg.MustRegister(m.duration)
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if got := mfs[0].GetMetric()[0].GetHistogram().GetSampleCount(); got != requests {
		t.Errorf("duration holds %d requests, want %d", got, requests)
	}
}

func TestCompleteRequestAndAnswer(t *testing.T) {
	var body map[string]any
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer "+testKey || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("request %s %s %v", r.Method, r.URL.Path, r.Header)
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		io.WriteString(w, `{"id":"x","choices":[{"message":{"role":"assistant","content":"{\"match\": true}"}},{"message":{"content":"other"}}]}`)
	})
	got, err := c.Complete(t.Context(), prompt, 64)
	if err != nil || got != `{"match": true}` {
		t.Fatalf("Complete = %q, %v", got, err)
	}
	enc, _ := json.Marshal(body)
	want := `{"max_tokens":64,"messages":[{"content":"PRIVATE TASK BODY","role":"user"}],"model":"some-model","response_format":{"type":"json_object"},"temperature":0}`
	if string(enc) != want {
		t.Errorf("body %s, want %s", enc, want)
	}
	// What the answer says is the caller's to count.
	wantCalls(t, c.Metrics, 1, nil)
}

func TestCompleteNoKeySendsNoHeader(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Header["Authorization"]; ok {
			t.Error("an Authorization header without a key")
		}
		io.WriteString(w, `{"choices":[{"message":{"content":""}}]}`)
	})
	c.Key = ""
	if _, err := c.Complete(t.Context(), prompt, 1); err != nil {
		t.Fatal(err)
	}
}

func TestCompleteFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		h    http.HandlerFunc
		want error
	}{
		{"500 echoing the key and prompt", func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			w.WriteHeader(500)
			io.WriteString(w, r.Header.Get("Authorization")+string(b))
		}, ErrHTTP},
		{"401", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }, ErrHTTP},
		{"304", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(304) }, ErrHTTP},
		{"not JSON", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, prompt) }, ErrBadResponse},
		{"no body", func(http.ResponseWriter, *http.Request) {}, ErrBadResponse},
		{"other JSON", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"error":"`+prompt+`"}`) }, ErrBadResponse},
		{"no choices", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"choices":[]}`) }, ErrBadResponse},
		{"null content", func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"choices":[{"message":{"content":null}}]}`)
		}, ErrBadResponse},
		{"content of another type", func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"choices":[{"message":{"content":{"match":true}}}]}`)
		}, ErrBadResponse},
		{"trailing data", func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"choices":[{"message":{"content":"x"}}]} {}`)
		}, ErrBadResponse},
		{"over the size cap", func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"choices":[{"message":{"content":"x"}}]}`+strings.Repeat(" ", maxResponseBytes))
		}, ErrBadResponse},
		{"broken off", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			io.WriteString(w, prompt)
		}, ErrTransport},
		{"not HTTP", func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			io.WriteString(conn, prompt+"\r\n\r\n")
			conn.Close()
		}, ErrTransport},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newClient(t, tc.h)
			got, err := c.Complete(t.Context(), prompt, 64)
			if got != "" || !errors.Is(err, tc.want) {
				t.Fatalf("Complete = %q, %v; want %v", got, err, tc.want)
			}
			noLeak(t, err)
			wantCalls(t, c.Metrics, 1, map[string]float64{CallError: 1})
		})
	}
}

func noLeak(t *testing.T, err error) {
	t.Helper()
	for _, s := range []string{testKey, prompt, "PRIVATE"} {
		if strings.Contains(err.Error(), s) {
			t.Errorf("the error holds %q: %v", s, err)
		}
	}
}

// An endless body is given up on at the cap, long before the timeout.
func TestCompleteStopsReadingAtTheCap(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, _ *http.Request) {
		chunk := strings.Repeat("x", 64<<10)
		for {
			if _, err := io.WriteString(w, chunk); err != nil {
				return
			}
		}
	})
	c.Timeout = time.Minute
	if _, err := c.Complete(t.Context(), prompt, 64); !errors.Is(err, ErrBadResponse) {
		t.Fatalf("err = %v, want ErrBadResponse", err)
	}
}

// A redirect would hand the prompt, and on the same host the key, to an
// address nobody configured. A caller's own redirect policy does not bring it
// back.
func TestCompleteFollowsNoRedirect(t *testing.T) {
	for _, status := range []int{301, 302, 303, 307, 308} {
		other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Errorf("%d was followed", status)
		}))
		c := newClient(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, status) })
		c.HTTP = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return nil }}
		_, err := c.Complete(t.Context(), prompt, 64)
		if !errors.Is(err, ErrHTTP) {
			t.Errorf("%d: err = %v, want ErrHTTP", status, err)
		}
		other.Close()
	}
}

func TestCompleteTimeout(t *testing.T) {
	for name, h := range map[string]func(w http.ResponseWriter){
		"before the headers": func(http.ResponseWriter) {},
		"inside the body": func(w http.ResponseWriter) {
			io.WriteString(w, `{"choices":`)
			w.(http.Flusher).Flush()
		},
	} {
		t.Run(name, func(t *testing.T) {
			done := make(chan struct{})
			c := newClient(t, func(w http.ResponseWriter, _ *http.Request) { h(w); <-done })
			t.Cleanup(func() { close(done) }) // before the server's Close
			c.Timeout = 50 * time.Millisecond
			start := time.Now()
			_, err := c.Complete(t.Context(), prompt, 64)
			if !errors.Is(err, ErrTimeout) {
				t.Fatalf("err = %v, want ErrTimeout", err)
			}
			if d := time.Since(start); d < 50*time.Millisecond || d > 5*time.Second {
				t.Errorf("gave up after %v", d)
			}
			wantCalls(t, c.Metrics, 1, map[string]float64{CallTimeout: 1})
		})
	}
}

// A cancelled caller says nothing about the endpoint (WL-REQ-32).
func TestCompleteCancelledCountsNothing(t *testing.T) {
	c := newClient(t, func(http.ResponseWriter, *http.Request) {})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Complete(ctx, prompt, 64); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	wantCalls(t, c.Metrics, 0, nil)
}

func TestCompleteUnreachable(t *testing.T) {
	c := newClient(t, func(http.ResponseWriter, *http.Request) {})
	c.URL = "http://127.0.0.1:1/?token=" + testKey
	_, err := c.Complete(t.Context(), prompt, 64)
	if !errors.Is(err, ErrTransport) || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("err = %v, want ErrTransport saying why", err)
	}
	noLeak(t, err)

	c.URL = "http://bad host/" + testKey
	if _, err := c.Complete(t.Context(), prompt, 64); !errors.Is(err, ErrTransport) {
		t.Fatalf("err = %v, want ErrTransport", err)
	} else {
		noLeak(t, err)
	}
}

func TestCompleteUnconfigured(t *testing.T) {
	var none *Client
	if _, err := none.Complete(t.Context(), prompt, 64); !errors.Is(err, ErrUnconfigured) {
		t.Fatalf("nil client: err = %v, want ErrUnconfigured", err)
	}
	c := &Client{Metrics: NewMetrics(prometheus.NewRegistry())}
	if _, err := c.Complete(t.Context(), prompt, 64); !errors.Is(err, ErrUnconfigured) {
		t.Fatalf("no URL: err = %v, want ErrUnconfigured", err)
	}
	wantCalls(t, c.Metrics, 0, map[string]float64{CallUnconfigured: 1})
	if _, err := (&Client{}).Complete(t.Context(), prompt, 64); !errors.Is(err, ErrUnconfigured) {
		t.Fatalf("no metrics: err = %v, want ErrUnconfigured", err)
	}
}

// The evaluator names the outcome of an answer without importing this package,
// so the two spellings are pinned here.
func TestAnswerOutcomesAreCallOutcomes(t *testing.T) {
	one := automations.Ask{Answer: automations.AnswerMatch, Targets: []string{"a"}}
	two := automations.Ask{Answer: automations.AnswerChoice, Targets: []string{"a", "b"}}
	for _, tc := range []struct {
		ask       automations.Ask
		raw, want string
	}{
		{one, `{"match": true}`, CallMatch},
		{one, `{"match": false}`, CallNoMatch},
		{two, `{"choice": 1}`, CallChoice},
		{two, `{"choice": null}`, CallNoChoice},
		{two, `released`, CallUnparseable},
	} {
		if _, got := tc.ask.Resolve(tc.raw); got != tc.want {
			t.Errorf("Resolve(%s) outcome = %q, want %q", tc.raw, got, tc.want)
		}
	}
}
