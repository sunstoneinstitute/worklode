package meter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/rates"
)

const (
	maxRequest = 32 << 20    // bytes of a request
	maxAnswer  = 64 << 20    // bytes of an answer that is not a stream, or of one event
	maxError   = 1 << 20     // bytes of an error answer
	writeWait  = time.Minute // for an agent that does not read its answer
)

var (
	errIdle    = errors.New("the provider went silent")
	errNoCount = errors.New("the provider did not count the tokens")
)

// refuse answers a request that the meter does not forward.
func (m *Meter) refuse(w http.ResponseWriter, r *http.Request, a *account, err error) {
	if r.Context().Err() == nil { // the agent has not given up by itself
		m.cfg.Metrics.refused(reasonFor(err))
	}
	m.log.Warn("the meter refused a call", "agent", a.agent, "why", m.clean(err))
	failFor(w, a, err)
}

// messages is one call to the model: bound it, hold the money, forward it,
// settle it.
func (m *Meter) messages(w http.ResponseWriter, r *http.Request, a *account) {
	no := func(err error) { m.refuse(w, r, a, err) }
	leave, err := a.enter()
	if err != nil {
		no(err)
		return
	}
	defer leave()
	body, req, err := readRequest(w, r, parseRequest)
	if err != nil {
		no(err)
		return
	}
	day := m.now().UTC()
	bound, err := m.bound(r, a, req, day)
	if status := (*providerError)(nil); errors.As(err, &status) {
		m.cfg.Metrics.refused(reasonFor(err))
		status.send(w)
		return
	}
	if err != nil {
		no(err)
		return
	}

	// The call goes on when the agent leaves: the provider charges for all of
	// it anyway, and only its end tells how much that is.
	ctx, stop := context.WithTimeout(context.WithoutCancel(r.Context()), m.maxCall)
	defer stop()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	c, err := a.admit(r.Context(), bound, func() { cancel(nil) })
	if err != nil {
		no(fmt.Errorf("%w (at most %d micros)", err, bound.micros()))
		return
	}
	f := &forwarding{m: m, a: a, c: c, req: req, day: day, ctx: ctx, w: w}
	f.idle = time.AfterFunc(m.maxIdle, func() { cancel(errIdle) })
	defer f.idle.Stop()
	// Whatever happens below, the call ends up settled.
	defer f.settleWorst()
	f.run(r, body)
}

// readRequest reads the body of a request and checks it with parse. It is the
// only way to a body, so nothing gets forwarded unchecked.
func readRequest(w http.ResponseWriter, r *http.Request, parse func([]byte) (*request, error)) ([]byte, *request, error) {
	if e := r.Header.Get("Content-Encoding"); e != "" && e != "identity" {
		return nil, nil, refuse("a compressed request")
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequest))
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		return nil, nil, errTooLarge
	}
	if err != nil {
		return nil, nil, err
	}
	req, err := parse(body)
	return body, req, err
}

// bound is the most that the call can cost. The size of the request gives a
// bound for nothing, but a loose one. Only when it does not fit does the meter
// ask the provider to count the tokens.
func (m *Meter) bound(r *http.Request, a *account, req *request, day time.Time) (pico, error) {
	speeds := []string{rates.Standard}
	if req.fast {
		speeds = append(speeds, rates.Fast)
	}
	var prices []Price
	for _, speed := range speeds {
		p, ok := m.cfg.Prices.Price(req.model, speed, day)
		if !ok {
			return 0, refused{what: fmt.Sprintf("the model %q at %s speed: it has no price", clip(req.model), speed), noPrice: true}
		}
		prices = append(prices, p)
	}
	worst := func(prompt int64) (most pico) {
		for _, p := range prices {
			most = max(most, p.worst(prompt, req.maxTokens, req.class, req.usOnly))
		}
		return most
	}
	free, left := a.money()
	if b := worst(req.prompt); !req.mustCount && b <= free {
		return b, nil
	}
	if b := worst(0); b > left {
		return b, nil // the output alone does not fit, so admit will refuse
	}
	n, err := m.count(r, a, req)
	if err != nil {
		return 0, err
	}
	// The count is an estimate that the provider calls close.
	n += n/20 + 2_000
	if !req.mustCount {
		n = min(n, req.prompt)
	}
	return worst(n), nil
}

// count asks the provider how many tokens the prompt has. It costs nothing.
func (m *Meter) count(r *http.Request, a *account, req *request) (int64, error) {
	resp, err := m.countCall(r, a, req.countBody())
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errNoCount, err)
	}
	var answer struct {
		InputTokens *int64 `json:"input_tokens"`
		Context     struct {
			Original int64 `json:"original_input_tokens"`
		} `json:"context_management"`
	}
	if json.Unmarshal(resp.body, &answer) != nil || answer.InputTokens == nil || *answer.InputTokens < 0 || *answer.InputTokens > maxOutput {
		return 0, fmt.Errorf("%w: its answer cannot be read", errNoCount)
	}
	return max(*answer.InputTokens, answer.Context.Original), nil
}

// countCall sends a token count and returns the whole answer. An answer other
// than 200 is a providerError.
func (m *Meter) countCall(r *http.Request, a *account, body []byte) (*providerError, error) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	resp, err := m.send(ctx, r, "/v1/messages/count_tokens", body)
	if err != nil {
		if r.Context().Err() == nil { // the agent is still there, so it is not that
			a.answered(false)
		}
		return nil, m.clean(err)
	}
	defer resp.Body.Close()
	answer, err := readAll(resp.Body, maxError)
	if err != nil {
		return nil, m.clean(err)
	}
	a.answered(resp.StatusCode < 500)
	got := &providerError{status: resp.StatusCode, header: m.answerHeader(resp.Header), body: m.scrub(answer)}
	if resp.StatusCode != http.StatusOK {
		return nil, got
	}
	return got, nil
}

// countTokens passes on a token count that the agent asks for.
func (m *Meter) countTokens(w http.ResponseWriter, r *http.Request, a *account) {
	leave, err := a.enter()
	if err != nil {
		m.refuse(w, r, a, err)
		return
	}
	defer leave()
	body, _, err := readRequest(w, r, parsePrompt)
	if err != nil {
		m.refuse(w, r, a, err)
		return
	}
	answer, err := m.countCall(r, a, body)
	if err != nil {
		var status *providerError
		if !errors.As(err, &status) {
			failFor(w, a, err)
			return
		}
		answer = status
	}
	answer.send(w)
}

// providerError is an answer of the provider that is passed on as it is.
type providerError struct {
	status int
	header http.Header
	body   []byte
}

func (p *providerError) Error() string { return fmt.Sprintf("the provider answered %d", p.status) }

func (p *providerError) send(w http.ResponseWriter) {
	status := p.status
	if status < 200 || status >= 300 && status < 400 {
		status = http.StatusBadGateway // a redirect is not for the agent
	}
	for name, values := range p.header {
		w.Header()[name] = values
	}
	w.WriteHeader(status)
	_, _ = w.Write(p.body)
}

// send makes a request to the provider with the real key. The transport is
// used directly, so no redirect is followed and nothing is sent twice: Go's
// transport repeats a POST only when nothing of it was written.
func (m *Meter) send(ctx context.Context, from *http.Request, path string, body []byte) (*http.Response, error) {
	u := *m.provider
	u.Path += path
	if from.URL.Query().Get("beta") == "true" {
		u.RawQuery = "beta=true"
	}
	out, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for name, values := range from.Header {
		if passToProvider(name) {
			out.Header[name] = values
		}
	}
	out.Header.Set("Content-Type", "application/json")
	out.Header.Set("Accept-Encoding", "identity")
	out.Header.Set("Authorization", "Bearer "+m.cfg.ProviderKey)
	return m.transport.RoundTrip(out)
}

// passToProvider reports whether an agent's header goes to the provider. The
// key does not, and neither does anything that names another account or makes a
// request repeatable.
func passToProvider(name string) bool {
	switch name {
	case "Accept", "User-Agent", "X-App", "Anthropic-Version", "Anthropic-Beta", "Anthropic-Dangerous-Direct-Browser-Access":
		return true
	}
	return strings.HasPrefix(name, "X-Stainless-") || strings.HasPrefix(name, "X-Claude-Code-")
}

// answerHeader is the part of the provider's header that the agent gets.
func (m *Meter) answerHeader(from http.Header) http.Header {
	to := http.Header{}
	for name, values := range from {
		switch name {
		case "Content-Type", "Request-Id", "Retry-After", "X-Should-Retry":
		default:
			if !strings.HasPrefix(name, "Anthropic-Ratelimit-") {
				continue
			}
		}
		for _, v := range values {
			to.Add(name, string(m.scrub([]byte(v))))
		}
	}
	return to
}

// clean makes an error safe to log.
func (m *Meter) clean(err error) error {
	return errors.New(string(m.scrub([]byte(err.Error()))))
}

// forwarding is one admitted call on its way.
type forwarding struct {
	m       *Meter
	a       *account
	c       *call
	req     *request
	day     time.Time
	ctx     context.Context
	idle    *time.Timer // cuts the call when the provider goes silent
	w       http.ResponseWriter
	settled bool
	left    bool // the agent does not read any more
}

func (f *forwarding) settle(cost pico, outcome string) {
	if !f.settled {
		f.settled = true
		f.a.settle(f.c, cost, outcome)
	}
}

// settleWorst is for a call whose end was not seen.
func (f *forwarding) settleWorst() { f.settle(f.c.bound, callUnseen) }

// settleReport settles by the provider's own account of the call. When that
// has something in it that the meter does not know, or comes to more than the
// bound, the meter's rule does not hold any more, so the launch must stop.
func (f *forwarding) settleReport(r report, model string) {
	cost, unknown := r.price(f.m.cfg.Prices, model, f.req.class, f.day)
	outcome := callReported
	switch {
	case unknown != "":
		outcome = callUnpriced
		f.a.stop("the meter cannot price " + string(f.m.scrub([]byte(unknown))))
		cost = max(cost, f.c.bound)
	case cost > f.c.bound:
		outcome = callUnpriced
		f.a.stop(fmt.Sprintf("a call cost %d micros, and the meter had worked out at most %d", cost.micros(), f.c.bound.micros()))
	}
	f.settle(cost, outcome)
}

func (f *forwarding) run(r *http.Request, body []byte) {
	if r.Context().Err() != nil {
		f.settle(0, callUnsent) // the agent left
		return
	}
	var connected atomic.Bool
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}
	f.idle.Reset(f.m.transport.ResponseHeaderTimeout + f.m.maxIdle)
	resp, err := f.m.send(httptrace.WithClientTrace(f.ctx, trace), r, "/v1/messages", body)
	f.idle.Reset(f.m.maxIdle)
	if err != nil {
		if !connected.Load() {
			f.settle(0, callUnsent)
		}
		f.settleWorst()
		f.lost("the provider did not answer", err)
		failFor(f.w, f.a, err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		f.runError(resp)
		return
	}
	header := f.m.answerHeader(resp.Header)
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch {
	case resp.Header.Get("Content-Encoding") != "" && resp.Header.Get("Content-Encoding") != "identity":
		f.settleReport(report{unknown: "a compressed answer"}, f.req.model)
		failFor(f.w, f.a, errStopped)
	case kind == "text/event-stream":
		f.runStream(resp.Body, header)
	default:
		f.runWhole(resp.Body, header)
	}
}

// lost records that the provider broke off, unless the meter itself did.
func (f *forwarding) lost(what string, err error) {
	if errors.Is(context.Cause(f.ctx), context.Canceled) {
		return
	}
	f.a.answered(false)
	f.m.log.Warn(what, "agent", f.a.agent, "err", f.m.clean(err))
}

// runError passes on an answer that is not a success. The provider does not
// charge for a request that it says has failed. An error that is not in its own
// format comes from something in between, and so says nothing about the call.
func (f *forwarding) runError(resp *http.Response) {
	body, err := readAll(resp.Body, maxError)
	var shape struct {
		Type  string `json:"type"`
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	own := err == nil && json.Unmarshal(body, &shape) == nil && shape.Type == "error" && shape.Error.Type != ""
	status := resp.StatusCode
	timeout := status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout || shape.Error.Type == "timeout_error"
	if own && status >= 400 && !timeout {
		f.settle(0, callFailed)
	} else {
		f.settleWorst()
	}
	f.a.answered(status < 500)
	f.m.log.Warn("the provider refused a call", "agent", f.a.agent, "status", status, "type", clip(string(f.m.scrub([]byte(shape.Error.Type)))))
	(&providerError{status: status, header: f.m.answerHeader(resp.Header), body: f.m.scrub(body)}).send(f.w)
}

// runWhole passes on an answer that comes in one piece.
func (f *forwarding) runWhole(from io.Reader, header http.Header) {
	body, err := readAll(from, maxAnswer)
	if err != nil {
		f.settleWorst()
		f.lost("an answer broke off", err)
		failFor(f.w, f.a, err)
		return
	}
	f.a.answered(true)
	var answer struct {
		Model string          `json:"model"`
		Usage json.RawMessage `json:"usage"`
	}
	if json.Unmarshal(body, &answer) != nil {
		answer.Usage = nil
	}
	f.settleReport(readUsage(answer.Usage), answer.Model)
	(&providerError{status: http.StatusOK, header: header, body: f.m.scrub(body)}).send(f.w)
}

// runStream passes on events as they come. It settles when it sees the last
// one, before the agent does, so that the agent's next call finds the money.
func (f *forwarding) runStream(from io.Reader, header http.Header) {
	for name, values := range header {
		f.w.Header()[name] = values
	}
	f.w.Header().Set("Cache-Control", "no-cache")
	f.w.WriteHeader(http.StatusOK)
	_ = http.NewResponseController(f.w).Flush()

	var (
		in    = bufio.NewReaderSize(from, 64<<10)
		model string
		usage *report
		ended bool // the model says it is done
	)
	for {
		raw, data, err := readEvent(in, func() { f.idle.Reset(f.m.maxIdle) })
		if err != nil {
			f.write(raw)
			if f.settled {
				return
			}
			f.settleWorst()
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			f.lost("a stream broke off", err)
			// Break the agent's stream the same way: a clean end would look
			// like a whole answer to a careless reader.
			panic(http.ErrAbortHandler)
		}
		var event struct {
			Type    string `json:"type"`
			Message struct {
				Model string          `json:"model"`
				Usage json.RawMessage `json:"usage"`
			} `json:"message"`
			Usage json.RawMessage `json:"usage"`
		}
		if len(data) > 0 && json.Unmarshal(data, &event) == nil && !f.settled {
			switch event.Type {
			case "message_start":
				f.a.answered(true)
				model = event.Message.Model
				if len(event.Message.Usage) > 0 {
					first := readUsage(event.Message.Usage)
					usage = &first
				}
			case "message_delta":
				if len(event.Usage) > 0 {
					later := readUsage(event.Usage)
					if usage == nil {
						usage = &report{}
					}
					usage.merge(later)
					ended = true
				}
			case "message_stop":
				if !ended {
					usage = &report{unknown: "a stream that ended without a usage report"}
				}
				f.settleReport(*usage, model)
			case "error":
				f.a.answered(false)
			}
		}
		f.write(raw)
	}
}

// write gives the agent a piece of its answer. When the agent has gone, the
// rest is read for its usage only.
func (f *forwarding) write(p []byte) {
	if f.left || len(p) == 0 {
		return
	}
	ctl := http.NewResponseController(f.w)
	_ = ctl.SetWriteDeadline(time.Now().Add(writeWait))
	_, err := f.w.Write(f.m.scrub(p))
	if err == nil {
		err = ctl.Flush()
	}
	f.left = err != nil
	_ = ctl.SetWriteDeadline(time.Time{}) // the connection may be used again
}

// readEvent reads one server-sent event: its bytes as they came, and its data.
// progress is called for every line. At the end of the stream it returns what
// was left over.
func readEvent(in *bufio.Reader, progress func()) (raw, data []byte, err error) {
	for {
		start := len(raw)
		for {
			part, err := in.ReadSlice('\n')
			raw = append(raw, part...)
			if err == bufio.ErrBufferFull && len(raw) < maxAnswer {
				continue
			}
			if err != nil {
				return raw, nil, err
			}
			break
		}
		progress()
		line := bytes.TrimRight(raw[start:], "\r\n")
		if len(line) == 0 {
			return raw, data, nil
		}
		if text, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			if data != nil {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimPrefix(text, []byte(" "))...)
		}
	}
}
