package meter

import (
	"encoding/json"
	"fmt"
	"math/big"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/rates"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestCostIsTheStores sends every token class through the meter, alone and
// together, and compares the settlement with what internal/store would record.
func TestCostIsTheStores(t *testing.T) {
	b := newBed(t, nil, nil)
	key := b.open(1, 9_000_000_000)
	tokens := []rates.Tokens{
		{}, {Input: 123_457}, {CacheWrite5m: 123_457}, {CacheWrite1h: 123_457}, {CacheRead: 123_457}, {Output: 123_457},
		{Input: 1, CacheWrite5m: 1, CacheWrite1h: 1, CacheRead: 1, Output: 1},
	}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 6 {
		n := func() int64 { return rng.Int64N(150_000) }
		tokens = append(tokens, rates.Tokens{Input: n(), CacheWrite5m: n(), CacheWrite1h: n(), CacheRead: n(), Output: n()})
	}
	for _, speed := range []string{rates.Standard, rates.Fast} {
		p, _ := testPrices.Price("plain", speed, time.Now())
		stored := store.ModelPrice{
			InputMicros: p.Rates.Input, CacheWrite5mMicros: p.Rates.CacheWrite5m, CacheWrite1hMicros: p.Rates.CacheWrite1h,
			CacheReadMicros: p.Rates.CacheRead, OutputMicros: p.Rates.Output,
		}
		for _, tok := range tokens {
			for _, stream := range []bool{false, true} {
				usage := fmt.Sprintf(`{"input_tokens":%d,"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":%d},"cache_read_input_tokens":%d,"output_tokens":%d,"speed":%q,"service_tier":"standard","inference_geo":"global"}`,
					max(tok.Input, 3), tok.CacheWrite5m+tok.CacheWrite1h, tok.CacheWrite5m, tok.CacheWrite1h, tok.CacheRead, max(tok.Output, 1), speed)
				tok := tok
				tok.Input, tok.Output = max(tok.Input, 3), max(tok.Output, 1) // the stream's first event has these
				b.fake.setAnswer(func(f *fakeProvider, w http.ResponseWriter, _ *http.Request, body []byte) { f.reply(w, body, usage) })
				// The text is long enough for the tokens that the answer claims.
				body := fmt.Sprintf(`{"model":"plain","speed":%q,"max_tokens":200000,"stream":%t,"inference_geo":"global","cache_control":{"type":"ephemeral","ttl":"1h"},"messages":[{"role":"user","content":%q}]}`,
					speed, stream, strings.Repeat("x", 700_000))
				b.want(b.call(1, key, body), 200, "")
				cost := b.last(kindSettle).Cost
				half := new(big.Int).Div(big.NewInt(int64(cost)+500_000), big.NewInt(1_000_000)).Int64()
				if got := fmt.Sprintf("%d.%06d", half/1e6, half%1e6); got != stored.Cost(tok) {
					t.Fatalf("%s %+v: the meter says %s, the store %s", speed, tok, got, stored.Cost(tok))
				}
			}
		}
	}
	if u := b.m.Usage(1); u.Stopped != "" || u.OutOfMoney || u.LastCallAt.IsZero() {
		t.Errorf("Usage = %+v", u)
	}
}

func TestPricesBesidesTheTokenClasses(t *testing.T) {
	list := append(PriceList{
		{Model: "aged", Speed: rates.Standard, From: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Rates: rates.Rates{Input: 1}},
		{Model: "aged", Speed: rates.Standard, From: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Rates: rates.Rates{Input: 2}},
	}, testPrices...)
	day := func(m time.Month) time.Time { return time.Date(2026, m, 1, 0, 0, 0, 0, time.UTC) }
	for _, c := range []struct {
		model string
		at    time.Time
		want  int64
	}{{"aged", day(5), 1}, {"aged", day(6), 2}, {"aged-20260203", day(7), 2}} {
		if p, ok := list.Price(c.model, rates.Standard, c.at); !ok || p.Rates.Input != c.want {
			t.Errorf("Price(%s, %s) = %+v, %t", c.model, c.at, p, ok)
		}
	}
	for _, c := range []struct{ model, speed string }{{"aged", rates.Fast}, {"other", rates.Standard}, {"", rates.Standard}} {
		if _, ok := list.Price(c.model, c.speed, day(7)); ok {
			t.Errorf("%q at %s speed has a price", c.model, c.speed)
		}
	}
	if _, ok := list.Price("aged", rates.Standard, time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC)); ok {
		t.Error("a price is in force before its day")
	}

	small, _ := list.Price("small", rates.Standard, day(7))
	at := rates.Tokens{Input: 40_000, CacheRead: 60_000, Output: 10}
	if got, want := small.cost(at, false), pico(40_000*100_000+60_000*10_000+10*500_000); got != want {
		t.Errorf("at the limit: %d, want %d", got, want)
	}
	at.CacheRead++
	if got, want := small.cost(at, false), pico(40_000*500_000+60_001*50_000+10*2_500_000); got != want {
		t.Errorf("above the limit: %d, want %d", got, want)
	}
	if got, want := small.cost(rates.Tokens{CacheRead: 1}, true), pico(11_000); got != want {
		t.Errorf("United States only: %d, want %d", got, want)
	}
	plain, _ := list.Price("plain", rates.Standard, day(7))
	if got, want := plain.cost(rates.Tokens{Input: 1}, true), pico(4_400_004); got != want {
		t.Errorf("the surcharge must round up: %d, want %d", got, want)
	}
	// The bound never undercuts what any split of the prompt can cost.
	rng := rand.New(rand.NewPCG(3, 4))
	for range 5_000 {
		prompt, out := rng.Int64N(200_000), rng.Int64N(5_000)
		class := inputClass(rng.IntN(3))
		left := prompt
		take := func(ok bool) int64 {
			if !ok {
				return 0
			}
			n := rng.Int64N(left + 1)
			left -= n
			return n
		}
		tok := rates.Tokens{CacheRead: take(true), CacheWrite5m: take(class >= cacheWrite5m), CacheWrite1h: take(class >= cacheWrite1h), Output: out}
		tok.Input = left
		us := rng.IntN(2) == 0
		if cost, worst := small.cost(tok, us), small.worst(prompt, out, class, us); cost > worst {
			t.Fatalf("%+v costs %d, and the bound is %d", tok, cost, worst)
		}
	}
}

// TestOneMicroShort finds the least reservation that admits a call. One micro
// less is refused, for good and without a word to the provider.
func TestOneMicroShort(t *testing.T) {
	b := newBed(t, nil, nil)
	b.fake.setCount(func(w http.ResponseWriter, _ []byte) { fmt.Fprint(w, `{"input_tokens":1000000}`) })
	b.want(b.call(1, b.open(1, 1_000_000), hello), 200, "message")
	bound := b.last(kindCall).Cost.micros()

	b.want(b.call(2, b.open(2, bound), hello), 200, "message")
	b.holds(2)
	if u := b.m.Usage(2); u.OutOfMoney {
		t.Errorf("Usage = %+v", u)
	}
	before := b.fake.calls()
	key := b.open(3, bound-1)
	got := b.call(3, key, hello)
	b.want(got, 402, "billing_error")
	if got.header.Get("X-Should-Retry") != "false" {
		t.Error("the refusal invites a retry")
	}
	if b.fake.calls() != before {
		t.Error("a refused call reached the provider")
	}
	if u := b.m.Usage(3); !u.OutOfMoney || u.SpentMicros != 0 {
		t.Errorf("Usage = %+v", u)
	}
	// A smaller call still fits: the refusal is about the call, not the key.
	b.want(b.call(3, key, strings.Replace(hello, "1000", "10", 1)), 200, "message")
}

// TestFiftyAtOnce lets subagents call together with money for a few at a time.
// All get their answer, because the ones that do not fit yet wait.
func TestFiftyAtOnce(t *testing.T) {
	b := newBed(t, nil, nil)
	b.fake.setAnswer(func(f *fakeProvider, w http.ResponseWriter, _ *http.Request, body []byte) {
		time.Sleep(5 * time.Millisecond)
		f.charge(testPrices[0].Rates, 10, 0, 0, 0, 5, 100)
		f.reply(w, body, `{"input_tokens":10,"output_tokens":5}`)
	})
	b.want(b.call(1, b.open(1, 1_000_000), helloStream), 200, "")
	bound := b.last(kindCall).Cost.micros()
	b.fake.peak, b.fake.charged = 0, new(big.Int)

	const together = 7
	spend := 50 * (pico(10*4_000_003 + 5*20_000_023)).micros()
	key := b.open(2, together*bound+spend)
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if got := b.call(2, key, helloStream); got.status != 200 || got.err != nil {
				t.Errorf("got %d %s %v", got.status, got.body, got.err)
			}
		})
	}
	stop := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		for {
			select {
			case <-stop:
				return
			default:
				b.holds(2)
			}
		}
	}()
	wg.Wait()
	close(stop)
	<-watched
	if b.fake.peak < 2 || b.fake.peak > together+1 {
		t.Errorf("%d calls ran at once, and there is money for %d", b.fake.peak, together)
	}
	if got, want := b.m.Usage(2).SpentMicros, pico(b.fake.truth().Int64()).micros(); got != want {
		t.Errorf("spent %d, the provider charged %d", got, want)
	}
}

// TestNothingAheadOfTheServer: a launch never spends more than the server knows
// it may have spent. A call that needs more waits for the next report, also
// after a restart, and does not count as being out of money.
func TestNothingAheadOfTheServer(t *testing.T) {
	const ahead, reserved = 1, 1_000_000 // less than any call costs
	b := newBed(t, func(c *Config) { c.AheadMicros = ahead }, func(m *Meter) { m.maxWait = 50 * time.Millisecond })
	key := b.open(1, reserved)
	for range 2 {
		before, spent := b.fake.calls(), b.m.Usage(1).SpentMicros
		b.want(b.call(1, key, hello), 429, "rate_limit_error")
		if u := b.m.Usage(1); b.fake.calls() != before || u.SpentMicros != spent || u.OutOfMoney || u.CeilingMicros != spent+ahead {
			t.Fatalf("Usage = %+v after a call that the server does not know of", u)
		}
		done := make(chan answer)
		go func() {
			for {
				if a := b.call(1, key, hello); a.status != 429 {
					done <- a
					return
				}
			}
		}()
		var ceiling int64
		eventually(t, "a call that waits", func() bool { ceiling = b.m.Usage(1).CeilingMicros; return ceiling > spent+ahead })
		b.m.Allow(1, ceiling-1)
		b.m.Allow(1, 0) // takes nothing back
		b.holds(1)
		if b.fake.calls() != before {
			t.Fatal("a call went out for more than was allowed")
		}
		b.m.Allow(1, ceiling)
		b.want(<-done, 200, "message")
		b.holds(1)
		if u := b.m.Usage(1); u.SpentMicros <= spent || u.SpentMicros > ceiling {
			t.Errorf("Usage = %+v, want at most %d spent", u, ceiling)
		}
		if err := b.m.Shutdown(); err != nil {
			t.Fatal(err)
		}
		b.start()
		key = b.open(1, reserved)
	}
	b.m.Allow(1, reserved*2)
	b.m.Allow(7, reserved) // nobody
	b.want(b.call(1, key, hello), 200, "message")
	if b.open(2, 0); b.m.Usage(2).CeilingMicros != 0 {
		t.Errorf("Usage = %+v, want no ceiling above the reservation", b.m.Usage(2))
	}
}

// TestFiftyForTheLastCall gives fifty calls the money of one that uses all of
// it. One gets it.
func TestFiftyForTheLastCall(t *testing.T) {
	b := newBed(t, nil, nil)
	b.fake.setCount(func(w http.ResponseWriter, _ []byte) { fmt.Fprint(w, `{"input_tokens":1000000}`) })
	b.fake.setAnswer(func(f *fakeProvider, w http.ResponseWriter, _ *http.Request, body []byte) { hangUp(w) })
	b.call(1, b.open(1, 1_000_000), helloStream)
	bound := b.last(kindCall).Cost.micros()
	before := b.fake.calls()
	key := b.open(2, bound)
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() { b.call(2, key, helloStream) })
	}
	wg.Wait()
	if n := b.fake.calls() - before; n != 1 {
		t.Errorf("%d calls reached the provider", n)
	}
	b.holds(2)
	if u := b.m.Usage(2); u.SpentMicros != bound || !u.OutOfMoney {
		t.Errorf("Usage = %+v, want %d spent", u, bound)
	}
}

// truePrompt is how many tokens a request really has: between one for every
// letter and one for four, and some that the provider adds.
func truePrompt(body []byte) int64 {
	var r struct {
		Messages []struct{ Content []struct{ Text string } }
	}
	_ = json.Unmarshal(body, &r)
	letters := int64(len(r.Messages[0].Content[0].Text))
	return 800 + letters/(letters%4+1)
}

// TestRandomCalls mixes everything that can happen to a call and checks the
// meter's rule after every step. At the end the meter must have counted at
// least what the provider charged.
func TestRandomCalls(t *testing.T) {
	for seed := range uint64(8) {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			rng := rand.New(rand.NewPCG(seed, 99))
			pick := func(n int64) int64 { mu.Lock(); defer mu.Unlock(); return rng.Int64N(n) }

			b := newBed(t, nil, func(m *Meter) { m.maxWait = 50 * time.Millisecond })
			b.fake.setAnswer(func(f *fakeProvider, w http.ResponseWriter, _ *http.Request, body []byte) {
				a := askedFor(body)
				price, _ := testPrices.Price(a.Model, rates.Standard, time.Now())
				// Any split of the prompt that the request allows.
				prompt := truePrompt(body)
				left := prompt
				take := func(ok bool) int64 {
					if !ok {
						return 0
					}
					n := pick(left + 1)
					left -= n
					return n
				}
				text := string(body)
				write1h := take(strings.Contains(text, `"1h"`))
				write5m := take(strings.Contains(text, "ephemeral"))
				read := take(true)
				output := pick(a.Max + 1)
				percent := int64(100 + 10*pick(2))
				geo := map[int64]string{100: "global", 110: "us"}[percent]
				rate := price.Rates
				if price.LongAbove > 0 && prompt > price.LongAbove {
					rate = price.Long
				}
				bill := func() { f.charge(rate, left, write5m, write1h, read, output, percent) }
				usage := fmt.Sprintf(`{"input_tokens":%d,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":%d,"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":%d},"inference_geo":%q}`,
					left, write5m+write1h, read, output, write5m, write1h, geo)
				switch pick(10) {
				case 0: // refuses, and charges nothing
					w.WriteHeader([]int{400, 429, 500, 529}[pick(4)])
					fmt.Fprint(w, `{"type":"error","error":{"type":"api_error","message":"no"}}`)
				case 1: // charges, but something in between answers
					bill()
					w.WriteHeader([]int{502, 504}[pick(2)])
					fmt.Fprint(w, "<html>")
				case 2:
					bill()
					hangUp(w)
				case 3: // breaks off somewhere
					bill()
					if !a.Stream {
						w.Header().Set("Content-Length", "1000")
						fmt.Fprint(w, `{"usage"`)
						hangUp(w)
					}
					w.Header().Set("Content-Type", "text/event-stream")
					all := strings.Join(events(a.Model, usage), "")
					fmt.Fprint(w, all[:pick(int64(len(all)))])
					w.(http.Flusher).Flush()
					hangUp(w)
				default:
					bill()
					f.reply(w, body, usage)
				}
			})
			b.fake.setCount(func(w http.ResponseWriter, body []byte) {
				n := truePrompt(body)
				fmt.Fprintf(w, `{"input_tokens":%d}`, n-pick(n/50+1)) // an estimate
			})
			const agents = 2
			var reserved [agents]int64
			var keys [agents]string
			for i := range agents {
				reserved[i] = 100_000 + pick(400_000)
				keys[i] = b.open(int64(i), reserved[i])
			}
			bodies := func() string {
				cache := []string{"", `,"cache_control":{"type":"ephemeral"}`, `,"cache_control":{"type":"ephemeral","ttl":"1h"}`}[pick(3)]
				size := pick(3_000)
				model := []string{"plain", "small"}[pick(2)]
				if model == "small" && pick(3) == 0 {
					size += 110_000
				}
				return fmt.Sprintf(`{"model":%q,"max_tokens":%d,"stream":%t,"messages":[{"role":"user","content":[{"type":"text","text":%q%s}]}]}`,
					model, 1+pick(1_500), pick(2) == 0, strings.Repeat("a", int(size)), cache)
			}
			for step := range 60 {
				var wg sync.WaitGroup
				for range 1 + pick(6) {
					agent := pick(agents)
					body := bodies()
					wg.Go(func() { b.call(agent, keys[agent], body) })
				}
				for i := range int64(agents) {
					b.holds(i)
				}
				if pick(8) == 0 { // the runner is killed with calls under way
					b.m.crash()
					wg.Wait()
					b.start()
					for i := range int64(agents) {
						if again := b.open(i, reserved[i]); again != keys[i] {
							t.Fatalf("step %d: another key after a crash", step)
						}
					}
				}
				wg.Wait()
				for i := range int64(agents) {
					b.holds(i)
					if u := b.m.Usage(i); u.SpentMicros > reserved[i] || u.Stopped != "" {
						t.Fatalf("step %d: Usage = %+v, reserved %d", step, u, reserved[i])
					}
				}
			}
			spent := new(big.Int)
			for i := range int64(agents) {
				u, err := b.m.Close(i)
				if err != nil || u.SpentMicros > reserved[i] {
					t.Errorf("Close = %+v, %v, reserved %d", u, err, reserved[i])
				}
				spent.Add(spent, big.NewInt(int64(b.m.account(i).settled)))
			}
			if truth := b.fake.truth(); spent.Cmp(truth) < 0 {
				t.Errorf("the meter counted %s, the provider charged %s", spent, truth)
			}
		})
	}
}

// crash ends the meter the way a killed process ends: nothing more is written,
// and the lock and the connections are gone.
func (m *Meter) crash() {
	m.journal.close()
	m.Pause() // so that hangUp waits for a number of calls that only falls
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, a := range m.accounts {
		a.hangUp()
	}
}
