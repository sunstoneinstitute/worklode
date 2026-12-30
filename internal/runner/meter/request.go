package meter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/sunstoneinstitute/worklode/internal/rates"
)

// request is what the meter needs to know of a call before it is made. The
// body itself goes to the provider as it came.
type request struct {
	model     string
	stream    bool
	maxTokens int64
	fast      bool
	usOnly    bool // may pay the surcharge for running in the United States
	class     inputClass
	// prompt is a number of tokens that the input cannot exceed, worked out
	// from the size of the body.
	prompt int64
	// mustCount is set when the size says nothing: a PDF is compressed, and
	// citations put marks around every sentence.
	mustCount bool
	body      value
}

const (
	// imageTokens is the most one image costs, whatever its size: the
	// provider scales it down. 4,784 at the highest resolution, and some room.
	imageTokens = 5_000
	// addedTokens is for text the provider adds by itself: the instructions
	// for using tools (804 tokens at most) and for a fixed output format.
	addedTokens = 2_000
	// maxOutput keeps nonsense out of the arithmetic.
	maxOutput = 1_000_000_000
)

// refused is a request that the meter does not forward because it cannot tell
// what it would cost.
type refused struct {
	what    string
	noPrice bool // it is the model, and not the request
}

func (r refused) Error() string { return "the meter does not allow " + r.what }

func refuse(format string, args ...any) error { return refused{what: fmt.Sprintf(format, args...)} }

// allowedFields are the members of a request whose cost the meter knows. The
// provider adds features as new members, and some of them cost money of their
// own or keep a conversation on the server, where its size cannot be seen. So
// everything else is refused by name.
var allowedFields = []string{
	"cache_control", "context_management", "diagnostics", "inference_geo", "max_tokens", "messages",
	"metadata", "model", "output_config", "output_format", "service_tier", "speed", "stop_sequences",
	"stream", "system", "temperature", "thinking", "tool_choice", "tools", "top_k", "top_p",
}

// countedFields are the members of a request that change how many tokens the
// provider counts.
var countedFields = []string{
	"cache_control", "context_management", "messages", "model", "output_config", "output_format", "speed",
	"system", "thinking", "tool_choice", "tools",
}

// messageFields are the members of a message. What is in its content is up to
// readBlocks, and clear_at only takes text away.
var messageFields = []string{"clear_at", "content", "output_config", "role"}

// parseRequest reads a call to the model.
func parseRequest(body []byte) (*request, error) {
	r, err := parsePrompt(body)
	if err != nil {
		return nil, err
	}
	r.maxTokens, err = strconv.ParseInt(string(r.body.get("max_tokens").raw), 10, 64)
	if err != nil || r.maxTokens < 0 || r.maxTokens > maxOutput {
		return nil, refuse("a request whose max_tokens is not a whole number")
	}
	switch s := r.body.get("stream"); s.kind {
	case 't':
		r.stream = true
	case 'f', 'n':
	default:
		return nil, refuse("a stream field that is neither true nor false")
	}
	return r, nil
}

// parsePrompt reads what a call and a token count have in common, and is the
// one place with the rules for it. They hold for a count although it costs
// nothing: the provider would fetch an image from any address in the request,
// and the address can carry data to a host that no tunnel may go to.
func parsePrompt(body []byte) (*request, error) {
	v, err := parseJSON(body)
	if err != nil {
		return nil, err
	}
	if v.kind != '{' {
		return nil, errJSON
	}
	for _, key := range v.keys {
		if !slices.Contains(allowedFields, key) {
			return nil, refuse("the request field %q", clip(key))
		}
	}
	r := &request{body: v, model: v.get("model").str()}
	if r.model == "" {
		return nil, refuse("a request without a model")
	}
	if err := r.readPriceFields(); err != nil {
		return nil, err
	}
	r.class = cacheClass(v)

	tools := map[string]int64{}
	for _, tool := range v.get("tools").vals {
		if err := r.readTool(tool, tools); err != nil {
			return nil, err
		}
	}
	r.prompt = v.tokens() + addedTokens
	if err := r.readBlocks(v.get("system"), tools); err != nil {
		return nil, err
	}
	for _, m := range v.get("messages").vals {
		if m.kind != '{' {
			return nil, refuse("a message that is not an object")
		}
		for _, key := range m.keys {
			if !slices.Contains(messageFields, key) {
				return nil, refuse("the message field %q", clip(key))
			}
		}
		if err := r.readBlocks(m.get("content"), tools); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// readPriceFields reads the fields that choose a price, and refuses a value
// whose price is not known.
func (r *request) readPriceFields() error {
	choice := func(field string, known ...string) (string, error) {
		f := r.body.get(field)
		if f.isNull() {
			return "", nil
		}
		if f.kind != '"' || !slices.Contains(known, f.str()) {
			return "", refuse("the value %s of %s", clip(string(f.raw)), field)
		}
		return f.str(), nil
	}
	speed, err := choice("speed", rates.Standard, rates.Fast)
	if err != nil {
		return err
	}
	r.fast = speed == rates.Fast
	if _, err := choice("service_tier", "auto", "standard_only"); err != nil {
		return err
	}
	geo, err := choice("inference_geo", "us", "global")
	if err != nil {
		return err
	}
	// Without the field, the provider account's default applies, and that can
	// be the dearer one.
	r.usOnly = geo != "global"

	cm := r.body.get("context_management")
	for i, key := range cm.keys {
		if key != "edits" {
			return refuse("the context_management field %q", clip(key))
		}
		for _, edit := range cm.vals[i].vals {
			// These two take text away. The third edit, compaction, makes a
			// model write a summary, which costs more than max_tokens says.
			if t := edit.get("type").str(); t != "clear_tool_uses_20250919" && t != "clear_thinking_20251015" {
				return refuse("the context edit %q", clip(t))
			}
		}
	}
	return nil
}

// cacheClass is the dearest cache write that the request asks for anywhere. A
// cache_control it cannot read counts as the dearest there is.
func cacheClass(v value) inputClass {
	class := noCacheWrite
	for i, item := range v.vals {
		if v.kind == '{' && v.keys[i] == "cache_control" && !item.isNull() {
			ttl := item.get("ttl")
			if item.kind == '{' && (ttl.isNull() || ttl.str() == "5m") {
				class = max(class, cacheWrite5m)
			} else {
				class = cacheWrite1h
			}
		}
		class = max(class, cacheClass(item))
	}
	return class
}

// readTool allows the tools that the agent runs itself and that it describes
// in full. A tool that the provider runs has a price of its own, and one that
// the provider describes has a description whose size is not in the request.
func (r *request) readTool(tool value, tools map[string]int64) error {
	if tool.kind != '{' {
		return refuse("a tool that is not an object")
	}
	if t := tool.get("type"); !t.isNull() && t.str() != "custom" {
		return refuse("the tool type %s", clip(string(t.raw)))
	}
	name := tool.get("name").str()
	tools[name] = max(tools[name], tool.tokens())
	return nil
}

// readBlocks goes through the content of a message, a tool result or the
// system prompt. It refuses blocks of an unknown kind and corrects r.prompt
// where a block's size in the request is not a bound of its size for the model.
func (r *request) readBlocks(content value, tools map[string]int64) error {
	switch content.kind {
	case '"', 'n':
		return nil
	case '[':
	default:
		return refuse("content that is neither text nor a list of blocks")
	}
	for _, b := range content.vals {
		var err error
		if c := b.get("citations"); c.kind == '{' && c.get("enabled").kind == 't' {
			r.mustCount = true
		}
		switch t := b.get("type").str(); t {
		case "text", "thinking", "redacted_thinking", "tool_use":
		case "tool_result", "search_result":
			err = r.readBlocks(b.get("content"), tools)
		case "image":
			source := b.get("source")
			if source.get("type").str() != "base64" {
				return refuse("an image that is not in the request itself")
			}
			r.prompt += imageTokens - source.get("data").tokens()
		case "document":
			source := b.get("source")
			switch source.get("type").str() {
			case "text":
			case "content":
				err = r.readBlocks(source.get("content"), tools)
			case "base64":
				r.mustCount = true
			default:
				return refuse("a document that is not in the request itself")
			}
		case "tool_reference":
			err = r.addReference(b.get("tool_name").str(), tools)
		case "tool_addition":
			tool := b.get("tool")
			switch tool.get("type").str() {
			case "tool_reference":
				err = r.addReference(tool.get("name").str(), tools)
			case "tool_definition":
				err = r.readTool(tool.get("definition"), tools)
			default:
				return refuse("the addition of a tool of type %q", clip(tool.get("type").str()))
			}
		case "tool_removal":
		default:
			return refuse("the content block type %q", clip(t))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// addReference counts a reference to a tool as the whole description of the
// tool: the provider puts that in its place, every time.
func (r *request) addReference(name string, tools map[string]int64) error {
	size, ok := tools[name]
	if !ok {
		return refuse("a reference to the tool %q, which the request does not describe", clip(name))
	}
	r.prompt += size
	return nil
}

// countBody is the request that asks the provider how long the prompt is.
func (r *request) countBody() []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, key := range r.body.keys {
		if !slices.Contains(countedFields, key) {
			continue
		}
		if b.Len() > 1 {
			b.WriteByte(',')
		}
		name, _ := json.Marshal(key)
		b.Write(name)
		b.WriteByte(':')
		b.Write(r.body.vals[i].raw)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// clip keeps an agent's text short in errors and logs.
func clip(s string) string {
	if len(s) > 80 {
		return s[:80] + "..."
	}
	return s
}
