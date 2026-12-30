// Package llm is a minimal client for an OpenAI-compatible chat-completions
// endpoint (WL-REQ-1624). Workflow automations ask it whether a prompt
// condition holds.
//
// A prompt carries untrusted task text and the request a key, so no error from
// this package quotes the request, the endpoint URL or the response.
package llm

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// DefaultTimeout bounds one call when Client.Timeout says nothing
// (WL-REQ-156).
const DefaultTimeout = 20 * time.Second

// maxResponseBytes caps what is read of a response. An answer is under a
// hundred bytes; the envelope around it is a few KiB.
const maxResponseBytes = 1 << 20

var (
	// ErrUnconfigured is returned by a client with no endpoint.
	ErrUnconfigured = errors.New("llm: no endpoint configured")
	// ErrTimeout is a call that did not finish in time.
	ErrTimeout = errors.New("llm: the call timed out")
	// ErrTransport is a call that got no response.
	ErrTransport = errors.New("llm: the request failed")
	// ErrHTTP is a response outside 2xx, a redirect included.
	ErrHTTP = errors.New("llm: the endpoint refused the request")
	// ErrBadResponse is a 2xx body that is not a chat completion.
	ErrBadResponse = errors.New("llm: the response is not a chat completion")
)

// Client calls one endpoint. A nil Client, or one with no URL, answers
// ErrUnconfigured.
type Client struct {
	URL   string // full endpoint, e.g. https://api.example.com/v1/chat/completions
	Key   string // bearer token; empty sends none
	Model string
	// Timeout bounds one call, reading the response included. 0 means
	// DefaultTimeout.
	Timeout time.Duration
	// HTTP overrides the default client. Its CheckRedirect is not used.
	HTTP    *http.Client
	Metrics *Metrics
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type responseFormat struct {
	Type string `json:"type"`
}

type request struct {
	Model          string         `json:"model"`
	Messages       []message      `json:"messages"`
	Temperature    float64        `json:"temperature"`
	MaxTokens      int            `json:"max_tokens"`
	ResponseFormat responseFormat `json:"response_format"`
}

// Complete sends prompt as the only message, at temperature 0 and asking for a
// JSON object, and returns the text of the answer. It records the outcome of a
// call that failed; the caller, who alone can read the answer, records the
// outcome of one that did not.
func (c *Client) Complete(ctx context.Context, prompt string, maxTokens int) (string, error) {
	if c == nil {
		return "", ErrUnconfigured
	}
	if c.URL == "" {
		c.Metrics.Call(CallUnconfigured)
		return "", ErrUnconfigured
	}
	start := time.Now()
	answer, err := c.complete(ctx, prompt, maxTokens)
	// The caller gave up, which says nothing about the endpoint (WL-REQ-32).
	if errors.Is(ctx.Err(), context.Canceled) && err != nil {
		return "", context.Canceled
	}
	c.Metrics.observe(time.Since(start))
	switch {
	case errors.Is(err, ErrTimeout):
		c.Metrics.Call(CallTimeout)
	case err != nil:
		c.Metrics.Call(CallError)
	}
	return answer, err
}

func (c *Client) complete(ctx context.Context, prompt string, maxTokens int) (string, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	body, err := json.Marshal(request{
		Model:          c.Model,
		Messages:       []message{{Role: "user", Content: prompt}},
		MaxTokens:      maxTokens,
		ResponseFormat: responseFormat{Type: "json_object"},
	})
	if err != nil {
		return "", fmt.Errorf("%w: encode the request", ErrTransport)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("%w: the endpoint is not a valid URL", ErrTransport)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}

	var hc http.Client
	if c.HTTP != nil {
		hc = *c.HTTP
	}
	// A 307 would carry the prompt to a host nobody configured.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := hc.Do(req)
	if err != nil {
		return "", transportError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		// Not the body: providers quote the key or the prompt back in it.
		return "", fmt.Errorf("%w: status %d", ErrHTTP, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return "", transportError(err)
	}
	if len(raw) > maxResponseBytes {
		return "", fmt.Errorf("%w: it is over %d bytes", ErrBadResponse, maxResponseBytes)
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content *string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("%w: it is not the expected JSON", ErrBadResponse)
	}
	if len(out.Choices) == 0 || out.Choices[0].Message.Content == nil {
		return "", fmt.Errorf("%w: it holds no message", ErrBadResponse)
	}
	return *out.Choices[0].Message.Content, nil
}

// transportError types a failed round trip. Only errors made by the network
// layer itself keep their text: url.Error quotes the endpoint, whose query may
// hold a key, and a protocol error quotes what the peer sent.
func transportError(err error) error {
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
		return ErrTimeout
	}
	var op *net.OpError
	var cert *tls.CertificateVerificationError
	switch {
	case errors.As(err, &op):
		return fmt.Errorf("%w: %v", ErrTransport, op)
	case errors.As(err, &cert):
		return fmt.Errorf("%w: %v", ErrTransport, cert)
	}
	return ErrTransport
}
