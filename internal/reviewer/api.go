package reviewer

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"time"
)

// A model of another vendor than the one that writes most of the code is a more
// independent reader. Those models run here, in this process, over their
// vendor's API: the loop below hands them the file tools of tree.go and nothing
// else, so they have no command line, no network and no other file.

// apiModel is how one model is reached and what it costs.
type apiModel struct {
	url    string
	keyEnv string
	wire   func(m apiModel) wire
	// Dollars per million tokens. They only feed the spending limit and the
	// report: the vendor's bill is the truth.
	input, cached, cacheWrite, output float64
	// A request with more than longFrom input tokens costs longInput and
	// longOutput times as much. Zero is a flat price.
	longFrom              int
	longInput, longOutput float64
}

var apiModels = map[string]apiModel{
	"gpt-6.2-sol": {url: "https://api.openai.com/v1/responses", keyEnv: "OPENAI_API_KEY", wire: newResponses,
		input: 2, cached: 0.1, cacheWrite: 2.5, output: 10, longFrom: 272_000, longInput: 2, longOutput: 1.5},
	"gemini-4-neon": {url: "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions", keyEnv: "GEMINI_API_KEY", wire: newChat,
		input: 3, cached: 0.15, cacheWrite: 3, output: 15},
}

// wire is one conversation in a vendor's format.
type wire interface {
	// request is the next request's body. With last, only the answer tool is
	// left.
	request(o Options, tools []tool, last bool) any
	// receive stores the model's turn and returns the tools it calls.
	receive(body []byte) ([]toolCall, usage, error)
	// reply stores the result of one call, or what the program says when call is
	// nil.
	reply(call *toolCall, text string)
}

type toolCall struct{ id, name, args string }

// usage is what one request used. input includes cached and cacheWrite.
type usage struct{ input, cached, cacheWrite, output int }

func (m apiModel) cost(u usage) float64 {
	in := float64(u.input-u.cached-u.cacheWrite)*m.input + float64(u.cached)*m.cached + float64(u.cacheWrite)*m.cacheWrite
	out := float64(u.output) * m.output
	if m.longFrom > 0 && u.input > m.longFrom {
		in, out = in*m.longInput, out*m.longOutput
	}
	return (in + out) / 1e6
}

const (
	answerTool = "answer"
	// maxTurns bounds one agent. The last turn can only answer.
	maxTurns = 80
	// maxBadAnswers is how often an answer that does not fit the schema, or a
	// turn without a tool call, is sent back.
	maxBadAnswers = 4
	maxAPIBody    = 32 << 20
)

// apiRetryWait is how long to wait after the nth failed try of one request. Half
// of it is chance, so that reviews that ran into one limit do not come back
// together.
var apiRetryWait = func(n int) time.Duration {
	d := min(2*time.Second<<min(n, 5), time.Minute)
	return d/2 + rand.N(d/2)
}

// maxAPITries bounds the tries of one request that fails. Being over the
// account's rate limit is no failure: that is waited out for as long as the
// review may take.
const maxAPITries = 7

// errBusy is the vendor asking for fewer requests.
var errBusy = errors.New("over the rate limit")

// runAPI is runAgent for an API model.
func runAPI(ctx context.Context, m apiModel, o Options, dir, system, prompt, schema string) (ans answer, err error) {
	var want schemaNode
	if err := json.Unmarshal([]byte(schema), &want); err != nil {
		return ans, fmt.Errorf("read the answer schema: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ans, fmt.Errorf("open the tree: %w", err)
	}
	defer root.Close()
	if os.Getenv(m.keyEnv) == "" {
		return ans, fmt.Errorf("%s needs its vendor's API key in %s; a Claude model, such as --model sonnet, runs through Claude Code instead", o.Model, m.keyEnv)
	}
	tools := append(treeTools[:len(treeTools):len(treeTools)],
		tool{answerTool, "Give your final answer. Call it once, when you are done.", json.RawMessage(schema)})
	w := m.wire(m)
	w.reply(nil, system)
	w.reply(nil, prompt)
	bad := 0
	for turn := 1; ; turn++ {
		body, err := json.Marshal(w.request(o, tools, turn >= maxTurns))
		if err != nil {
			return ans, fmt.Errorf("write the request: %w", err)
		}
		got, lost, err := m.post(ctx, body)
		// An answer lost on the way is billed. Its request counts in full, at the
		// three bytes or so that a token has.
		ans.cost += float64(lost) * m.cost(usage{input: len(body) / 3})
		if err != nil {
			return ans, err
		}
		calls, u, err := w.receive(got)
		ans.cost += m.cost(u)
		if err != nil {
			return ans, fmt.Errorf("the reviewer agent failed: %w", err)
		}
		if len(calls) == 0 {
			bad++
			w.reply(nil, "Call the answer tool with your final answer.")
		}
		for _, c := range calls {
			if c.name != answerTool {
				w.reply(&c, callTreeTool(root, c.name, []byte(c.args)))
				continue
			}
			if err := want.check("", []byte(c.args)); err != nil {
				bad++
				w.reply(&c, "error: the answer does not fit its schema: "+err.Error()+". Call answer again.")
				continue
			}
			ans.output = json.RawMessage(c.args)
			return ans, nil
		}
		if bad >= maxBadAnswers || turn >= maxTurns {
			return ans, errors.New("the reviewer agent gave no usable answer")
		}
	}
}

// errLost is an answer the vendor gave, and bills, that did not arrive whole.
var errLost = errors.New("the answer was cut off")

// post sends one request, again when the vendor is busy or the connection fails.
// lost is how many answers did not arrive.
func (m apiModel) post(ctx context.Context, body []byte) (got []byte, lost int, err error) {
	failed := 0
	for try := 0; ; try++ {
		got, wait, err := m.postOnce(ctx, body)
		if errors.Is(err, errLost) {
			lost++
		}
		if !errors.Is(err, errBusy) {
			failed++
		}
		if err == nil || wait < 0 || failed >= maxAPITries {
			return got, lost, err
		}
		select {
		case <-ctx.Done():
			return nil, lost, fmt.Errorf("the reviewer agent did not finish: %w: %w", ctx.Err(), err)
		case <-time.After(max(wait, apiRetryWait(try))):
		}
	}
}

// postOnce returns how long to wait before another try, or less than zero when
// another try is no use.
func (m apiModel) postOnce(ctx context.Context, body []byte) (got []byte, wait time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.url, bytes.NewReader(body))
	if err != nil {
		return nil, -1, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+os.Getenv(m.keyEnv))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, -1, fmt.Errorf("the reviewer agent did not finish: %w", ctx.Err())
		}
		return nil, 0, fmt.Errorf("ask the reviewer's model: %w", err)
	}
	defer res.Body.Close()
	got, err = io.ReadAll(io.LimitReader(res.Body, maxAPIBody))
	if res.StatusCode == http.StatusOK {
		if err != nil {
			return nil, 0, fmt.Errorf("ask the reviewer's model: %w: %w", errLost, err)
		}
		return got, 0, nil
	}
	err = fmt.Errorf("ask the reviewer's model: status %d: %s", res.StatusCode, tail(string(got)))
	switch {
	case res.StatusCode >= http.StatusInternalServerError:
		return nil, retryAfter(res.Header), err
	// An account without credit answers 429 too, and waiting does not help it.
	case res.StatusCode == http.StatusTooManyRequests && !bytes.Contains(got, []byte("insufficient_quota")):
		return nil, retryAfter(res.Header), fmt.Errorf("%w: %w", errBusy, err)
	}
	return nil, -1, err
}

// retryAfter is how long the vendor asks to wait, in seconds or until a date. The
// review's own time limit ends a wait that is too long.
func retryAfter(h http.Header) time.Duration {
	v := h.Get("Retry-After")
	if s, err := strconv.Atoi(v); err == nil {
		return max(0, time.Duration(s)*time.Second)
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(0, time.Until(t))
	}
	return 0
}

// responses speaks OpenAI's Responses API, without storing anything there.
type responses struct {
	system string
	items  []any
}

func newResponses(apiModel) wire { return &responses{} }

func (w *responses) request(o Options, tools []tool, last bool) any {
	type fn struct {
		Type string `json:"type"`
		tool
		Strict bool `json:"strict"`
	}
	var fns []fn
	for _, t := range tools {
		fns = append(fns, fn{Type: "function", tool: t})
	}
	req := map[string]any{"model": o.Model, "store": false, "include": []string{"reasoning.encrypted_content"},
		"reasoning": map[string]string{"effort": o.Effort}, "instructions": w.system, "input": w.items, "tools": fns}
	if last {
		req["tool_choice"] = map[string]string{"type": "function", "name": answerTool}
	}
	return req
}

func (w *responses) receive(body []byte) ([]toolCall, usage, error) {
	var res struct {
		Status     string            `json:"status"`
		Output     []json.RawMessage `json:"output"`
		Incomplete struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Usage struct {
			Input   int `json:"input_tokens"`
			Details struct {
				Cached int `json:"cached_tokens"`
				Write  int `json:"cache_write_tokens"`
			} `json:"input_tokens_details"`
			Output int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, usage{}, fmt.Errorf("read the model's answer: %w", err)
	}
	u := usage{res.Usage.Input, res.Usage.Details.Cached, res.Usage.Details.Write, res.Usage.Output}
	if res.Status != "completed" {
		return nil, u, fmt.Errorf("the model stopped early: %s", cmp.Or(res.Incomplete.Reason, res.Status, "no status"))
	}
	var calls []toolCall
	for _, item := range res.Output {
		w.items = append(w.items, item)
		var c struct {
			Type string `json:"type"`
			ID   string `json:"call_id"`
			Name string `json:"name"`
			Args string `json:"arguments"`
		}
		if err := json.Unmarshal(item, &c); err != nil {
			return nil, u, fmt.Errorf("read the model's answer: %w", err)
		}
		if c.Type == "function_call" {
			calls = append(calls, toolCall{c.ID, c.Name, c.Args})
		}
	}
	return calls, u, nil
}

func (w *responses) reply(call *toolCall, text string) {
	switch {
	case call != nil:
		w.items = append(w.items, map[string]string{"type": "function_call_output", "call_id": call.id, "output": text})
	case w.system == "":
		w.system = text
	default:
		w.items = append(w.items, map[string]string{"role": "user", "content": text})
	}
}

// chat speaks the Chat Completions format, which Gemini answers too.
type chat struct{ messages []any }

func newChat(apiModel) wire { return &chat{} }

func (w *chat) request(o Options, tools []tool, last bool) any {
	type fn struct {
		Type     string `json:"type"`
		Function tool   `json:"function"`
	}
	var fns []fn
	for _, t := range tools {
		fns = append(fns, fn{"function", t})
	}
	req := map[string]any{"model": o.Model, "reasoning_effort": o.Effort, "messages": w.messages, "tools": fns}
	if last {
		req["tool_choice"] = map[string]any{"type": "function", "function": map[string]string{"name": answerTool}}
	}
	return req
}

func (w *chat) receive(body []byte) ([]toolCall, usage, error) {
	var res struct {
		Choices []struct {
			Reason  string          `json:"finish_reason"`
			Message json.RawMessage `json:"message"`
		} `json:"choices"`
		Usage struct {
			Input   int `json:"prompt_tokens"`
			Details struct {
				Cached int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			Total int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, usage{}, fmt.Errorf("read the model's answer: %w", err)
	}
	// Reasoning is billed as output, and only the total counts it.
	u := usage{input: res.Usage.Input, cached: res.Usage.Details.Cached, output: res.Usage.Total - res.Usage.Input}
	if len(res.Choices) == 0 {
		return nil, u, errors.New("the model gave no choice")
	}
	c := res.Choices[0]
	if c.Reason != "stop" && c.Reason != "tool_calls" {
		return nil, u, fmt.Errorf("the model stopped early: %s", c.Reason)
	}
	// The message goes back as it came: it carries the model's signed reasoning.
	w.messages = append(w.messages, c.Message)
	var msg struct {
		Calls []struct {
			ID       string `json:"id"`
			Function struct {
				Name string `json:"name"`
				Args string `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	}
	if err := json.Unmarshal(c.Message, &msg); err != nil {
		return nil, u, fmt.Errorf("read the model's answer: %w", err)
	}
	var calls []toolCall
	for _, t := range msg.Calls {
		calls = append(calls, toolCall{t.ID, t.Function.Name, t.Function.Args})
	}
	return calls, u, nil
}

func (w *chat) reply(call *toolCall, text string) {
	switch {
	case call != nil:
		w.messages = append(w.messages, map[string]string{"role": "tool", "tool_call_id": call.id, "content": text})
	case len(w.messages) == 0:
		w.messages = append(w.messages, map[string]string{"role": "system", "content": text})
	default:
		w.messages = append(w.messages, map[string]string{"role": "user", "content": text})
	}
}

// schemaNode is the part of JSON Schema the answers use. The vendors do not all
// hold a model to its schema, and an answer without its findings must not read as
// a change without faults.
type schemaNode struct {
	Type       string                `json:"type"`
	Properties map[string]schemaNode `json:"properties"`
	Items      *schemaNode           `json:"items"`
	Required   []string              `json:"required"`
	Enum       []string              `json:"enum"`
	Minimum    *float64              `json:"minimum"`
	Maximum    *float64              `json:"maximum"`
}

// countFields is how many fields the object raw has, equal names included.
func countFields(raw json.RawMessage) (n int, err error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if _, err := d.Token(); err != nil {
		return 0, err
	}
	for ; d.More(); n++ {
		var value json.RawMessage
		if _, err := d.Token(); err != nil {
			return 0, err
		}
		if err := d.Decode(&value); err != nil {
			return 0, err
		}
	}
	return n, nil
}

func (s schemaNode) check(at string, raw json.RawMessage) error {
	wrong := func(v any) error {
		if err := json.Unmarshal(raw, v); err != nil || string(bytes.TrimSpace(raw)) == "null" {
			return fmt.Errorf("%s must be of type %s", cmp.Or(at, "it"), s.Type)
		}
		return nil
	}
	switch s.Type {
	case "object":
		var v map[string]json.RawMessage
		if err := wrong(&v); err != nil {
			return err
		}
		for _, k := range s.Required {
			if _, ok := v[k]; !ok {
				return fmt.Errorf("%s is missing", at+"."+k)
			}
		}
		// The answer is decoded into a struct, which takes any spelling of a name and
		// the last of two equal ones. A second "findings" would replace the findings.
		if n, err := countFields(raw); err != nil || n != len(v) {
			return fmt.Errorf("%s gives a field twice", cmp.Or(at, "it"))
		}
		for k := range v {
			if _, ok := s.Properties[k]; !ok {
				return fmt.Errorf("%s is not a field of the answer", at+"."+k)
			}
		}
		for k, sub := range s.Properties {
			if got, ok := v[k]; ok {
				if err := sub.check(at+"."+k, got); err != nil {
					return err
				}
			}
		}
	case "array":
		var v []json.RawMessage
		if err := wrong(&v); err != nil {
			return err
		}
		for i, got := range v {
			if err := s.Items.check(fmt.Sprintf("%s[%d]", at, i), got); err != nil {
				return err
			}
		}
	case "string":
		var v string
		if err := wrong(&v); err != nil {
			return err
		}
		ok := len(s.Enum) == 0
		for _, e := range s.Enum {
			ok = ok || e == v
		}
		if !ok {
			return fmt.Errorf("%s must be one of %q", at, s.Enum)
		}
	case "integer":
		return wrong(new(int64))
	case "number":
		var v float64
		if err := wrong(&v); err != nil {
			return err
		}
		if s.Minimum != nil && v < *s.Minimum || s.Maximum != nil && v > *s.Maximum {
			return fmt.Errorf("%s must be from %v to %v", at, *s.Minimum, *s.Maximum)
		}
	case "boolean":
		return wrong(new(bool))
	}
	return nil
}
