package meter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/rates"
)

// report is a usage object of the provider: the members that carry a cost, and
// what the meter could not read.
type report struct {
	tokens rates.Tokens
	// written is every token written to the cache. tokens splits them by
	// lifetime as far as the provider did; a stream splits them in its first
	// event only.
	written int64
	speed   string
	geo     string
	attempt []attempt
	unknown string // a member or value whose cost is not known
}

// attempt is one entry of iterations: one run of a model inside the call.
type attempt struct {
	model string // empty means the answer's own model
	report
}

// readUsage reads a usage object. A member it does not know may stand for
// money, so a value other than nothing makes the whole report unknown.
func readUsage(raw json.RawMessage) report {
	var r report
	var members map[string]json.RawMessage
	if json.Unmarshal(raw, &members) != nil || members == nil {
		r.unknown = "a usage report that cannot be read"
		return r
	}
	mark := func(format string, args ...any) {
		if r.unknown == "" {
			r.unknown = fmt.Sprintf(format, args...)
		}
	}
	number := func(path string, raw json.RawMessage) int64 {
		var n *int64
		if json.Unmarshal(raw, &n) != nil || n != nil && *n < 0 {
			mark("the usage field %s = %s", path, clip(string(raw)))
			return 0
		}
		if n == nil {
			return 0
		}
		return *n
	}
	word := func(name string, raw json.RawMessage, known ...string) string {
		var s *string
		if json.Unmarshal(raw, &s) != nil || s != nil && *s != "" && !slices.Contains(known, *s) {
			mark("the usage field %s = %s", name, clip(string(raw)))
			return ""
		}
		if s == nil {
			return ""
		}
		return *s
	}
	// inside reads an object whose members are all numbers.
	inside := func(name string, raw json.RawMessage, into map[string]*int64) {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil {
			mark("the usage field %s = %s", name, clip(string(raw)))
			return
		}
		for key, raw := range m {
			if to, ok := into[key]; ok {
				*to = number(name+"."+key, raw)
			} else if !isNothing(raw) {
				mark("the usage field %s.%s = %s", name, clip(key), clip(string(raw)))
			}
		}
	}

	var thinking, searches, fetches, executions int64
	for name, raw := range members {
		switch name {
		case "input_tokens":
			r.tokens.Input = number(name, raw)
		case "output_tokens":
			r.tokens.Output = number(name, raw)
		case "cache_read_input_tokens":
			r.tokens.CacheRead = number(name, raw)
		case "cache_creation_input_tokens":
			r.written = number(name, raw)
		case "cache_creation":
			inside(name, raw, map[string]*int64{
				"ephemeral_5m_input_tokens": &r.tokens.CacheWrite5m,
				"ephemeral_1h_input_tokens": &r.tokens.CacheWrite1h,
			})
		case "output_tokens_details": // a part of output_tokens
			inside(name, raw, map[string]*int64{"thinking_tokens": &thinking})
		case "server_tool_use":
			inside(name, raw, map[string]*int64{
				"web_search_requests": &searches, "web_fetch_requests": &fetches, "code_execution_requests": &executions,
			})
		case "speed":
			r.speed = word(name, raw, rates.Standard, rates.Fast)
		case "inference_geo":
			r.geo = word(name, raw, "us", "global", "not_available")
		case "service_tier":
			word(name, raw, "standard", "priority", "batch")
		case "iterations":
			var list []json.RawMessage
			if json.Unmarshal(raw, &list) != nil {
				mark("the usage field iterations = %s", clip(string(raw)))
			}
			for _, one := range list {
				a := readAttempt(one)
				if a.unknown != "" {
					mark("%s", a.unknown)
				}
				r.attempt = append(r.attempt, a)
			}
		default:
			if !isNothing(raw) {
				mark("the usage field %s = %s", clip(name), clip(string(raw)))
			}
		}
	}
	if searches+fetches+executions > 0 {
		mark("the use of a tool that the provider runs")
	}
	return r
}

// readAttempt reads one entry of iterations: a usage object with a type and
// sometimes a model.
func readAttempt(raw json.RawMessage) attempt {
	var a attempt
	var members map[string]json.RawMessage
	if json.Unmarshal(raw, &members) != nil || members == nil {
		a.unknown = "a usage report that cannot be read"
		return a
	}
	var kind string
	_ = json.Unmarshal(members["type"], &kind)
	_ = json.Unmarshal(members["model"], &a.model)
	delete(members, "type")
	delete(members, "model")
	rest, _ := json.Marshal(members)
	a.report = readUsage(rest)
	switch kind {
	case "message", "compaction", "advisor_message", "fallback_message":
	default:
		a.unknown = fmt.Sprintf("the usage of an iteration of type %q", clip(kind))
	}
	return a
}

// isNothing reports whether a value says that there is nothing to pay for.
func isNothing(raw json.RawMessage) bool {
	switch string(bytes.TrimSpace(raw)) {
	case "null", "0", "false", `""`, "{}", "[]":
		return true
	}
	return false
}

// merge brings a later usage object of the same answer into r. The counts are
// cumulative, and a later object may leave out what has not changed.
func (r *report) merge(later report) {
	r.tokens.Input = max(r.tokens.Input, later.tokens.Input)
	r.tokens.CacheWrite5m = max(r.tokens.CacheWrite5m, later.tokens.CacheWrite5m)
	r.tokens.CacheWrite1h = max(r.tokens.CacheWrite1h, later.tokens.CacheWrite1h)
	r.tokens.CacheRead = max(r.tokens.CacheRead, later.tokens.CacheRead)
	r.written = max(r.written, later.written)
	r.tokens.Output = max(r.tokens.Output, later.tokens.Output)
	if later.speed != "" {
		r.speed = later.speed
	}
	if later.geo != "" {
		r.geo = later.geo
	}
	if len(later.attempt) > 0 {
		r.attempt = later.attempt
	}
	if r.unknown == "" {
		r.unknown = later.unknown
	}
}

// billed is the tokens by price class. Cache writes that the provider did not
// split are taken as the dearest kind that the request asked for.
func (r report) billed(class inputClass) rates.Tokens {
	t := r.tokens
	if rest := r.written - t.CacheWrite5m - t.CacheWrite1h; rest > 0 {
		if class == cacheWrite1h {
			t.CacheWrite1h += rest
		} else {
			t.CacheWrite5m += rest
		}
	}
	return t
}

// price is what the call cost that r reports on, answered by model. unknown is
// not empty when part of it could not be priced.
func (r report) price(prices Prices, model string, class inputClass, day time.Time) (cost pico, unknown string) {
	unknown = r.unknown
	one := func(model string, r report) pico {
		speed := r.speed
		if speed == "" {
			speed = rates.Standard
		}
		p, ok := prices.Price(model, speed, day)
		if !ok {
			unknown = fmt.Sprintf("an answer by the model %q at %s speed, which has no price", clip(model), speed)
			return 0
		}
		return p.cost(r.billed(class), r.geo == "us")
	}
	// The top level leaves out some of the runs that iterations lists, and an
	// answer need not list any. The dearer reading counts.
	cost = one(model, r)
	var sum pico
	for _, a := range r.attempt {
		m := a.model
		if m == "" {
			m = model
		}
		if a.speed == "" {
			a.speed = r.speed
		}
		if a.geo == "" {
			a.geo = r.geo
		}
		sum = sum.plus(one(m, a.report))
	}
	return max(cost, sum), unknown
}
