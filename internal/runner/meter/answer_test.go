package meter

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/rates"
)

func TestAnswer(t *testing.T) {
	prices := PriceList{{Model: "m", Speed: rates.Standard, Rates: rates.Rates{
		Input: 5_000_000, CacheWrite5m: 6_250_000, CacheWrite1h: 10_000_000, CacheRead: 500_000, Output: 25_000_000}}}
	a := Answer{Model: "m-20260102"}
	// As a stream has it: the prompt first, the answer's length at the end.
	a.Add(json.RawMessage(`{"input_tokens":10,"cache_creation_input_tokens":2000,"cache_read_input_tokens":1000,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":2000},"output_tokens":1,"service_tier":"standard"}`))
	a.Add(json.RawMessage(`{"output_tokens":400}`))
	want := int64(10*5 + 2000*10 + 1000/2 + 400*25)
	if got, unknown := a.Micros(prices, time.Now()); got != want || unknown != "" {
		t.Errorf("it costs %d (%s), want %d", got, unknown, want)
	}
	if got, speed := a.Tokens(); got != (rates.Tokens{Input: 10, CacheWrite1h: 2000, CacheRead: 1000, Output: 400}) || speed != rates.Standard {
		t.Errorf("Tokens = %+v at %s", got, speed)
	}
	if _, unknown := (&Answer{Model: "other"}).Micros(prices, time.Now()); !strings.Contains(unknown, "no price") {
		t.Errorf("a model without a price: %q", unknown)
	}
	a.Add(json.RawMessage(`{"gold_tokens":7}`))
	if _, unknown := a.Micros(prices, time.Now()); !strings.Contains(unknown, "gold_tokens") {
		t.Errorf("a usage field that nobody knows: %q", unknown)
	}
}

// A meter without a model gives an agent all but the model.
func TestNoModel(t *testing.T) {
	b := newBed(t, func(c *Config) { c.NoModel, c.ProviderKey, c.ProviderURL, c.Prices = true, "", "", nil }, nil)
	b.open(1, 5_000_000)
	client := b.socketClient(1)
	resp, err := client.Post("http://meter/v1/messages", "application/json", strings.NewReader(`{"model":"m","max_tokens":10}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || b.fake.calls() != 0 {
		t.Errorf("a model call: %s, and %d calls at the provider", resp.Status, b.fake.calls())
	}
	if u := b.m.Usage(1); u.SpentMicros != 0 || u.Stopped != "" {
		t.Errorf("Usage = %+v", u)
	}
	if _, err := New(Config{Dir: t.TempDir(), Sockets: t.TempDir(), NoModel: true, ProviderKey: "a-provider-key"}); err == nil {
		t.Error("a meter without a model took a provider key")
	}
	if _, err := New(Config{Dir: t.TempDir(), Sockets: t.TempDir(), NoModel: true, Listen: "127.0.0.1:0"}); err == nil {
		t.Error("a meter without a model listens on TCP")
	}
}
