package meter

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
)

// withField is a small request with one more field.
func withField(field string) string {
	return `{"model":"plain","max_tokens":10,"messages":[{"role":"user","content":"hello"}],` + field + `}`
}

// withBlock is a small request whose message holds one block.
func withBlock(block string) string {
	return `{"model":"plain","max_tokens":10,"tools":[{"name":"look","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":[` + block + `]}]}`
}

// refusedRequests is what the meter does not forward, neither as a call nor as
// a token count. It could cost more than the request shows, or it makes the
// provider fetch something from an address that the agent chose.
var refusedRequests = map[string]string{
	"an unknown field":             withField(`"turbo":true`),
	"fallback models":              withField(`"fallbacks":[{"model":"small"}]`),
	"fallbacks by default":         withField(`"fallbacks":"default"`),
	"a conversation on the server": withField(`"thread":{"id":"x"}`),
	"a container":                  withField(`"container":"c"`),
	"an MCP server":                withField(`"mcp_servers":[{"type":"url","url":"https://a.example"}]`),
	"compaction":                   withField(`"context_management":{"edits":[{"type":"compact_20260112"}]}`),
	"an unknown edit":              withField(`"context_management":{"edits":[{"type":"clear_all_20300101"}]}`),
	"an unknown speed":             withField(`"speed":"ludicrous"`),
	"an unknown tier":              withField(`"service_tier":"gold"`),
	"an unknown place":             withField(`"inference_geo":"moon"`),
	"web search":                   withField(`"tools":[{"type":"web_search_20260318","name":"web_search"}]`),
	"code execution":               withField(`"tools":[{"type":"code_execution_20260521","name":"code_execution"}]`),
	"an advisor":                   withField(`"tools":[{"type":"advisor_20260301","name":"advisor","model":"small"}]`),
	"a tool that is described by the provider": withField(`"tools":[{"type":"computer_toolset_20260801","name":"computer"}]`),
	"a tool that is no object":                 withField(`"tools":["web_search"]`),
	"an image by address":                      withBlock(`{"type":"image","source":{"type":"url","url":"https://a.example/x.png"}}`),
	"an image by file":                         withBlock(`{"type":"image","source":{"type":"file","file_id":"f"}}`),
	"a document by address":                    withBlock(`{"type":"document","source":{"type":"url","url":"https://a.example/x.pdf"}}`),
	"a hidden image":                           withBlock(`{"type":"tool_result","tool_use_id":"1","content":[{"type":"image","source":{"type":"url","url":"https://a.example"}}]}`),
	"an image inside a document":               withBlock(`{"type":"document","source":{"type":"content","content":[{"type":"image","source":{"type":"url","url":"https://a.example"}}]}}`),
	"an unknown block":                         withBlock(`{"type":"hologram"}`),
	"a server tool's result":                   withBlock(`{"type":"web_search_tool_result","tool_use_id":"1","content":[]}`),
	"an unknown tool reference":                withBlock(`{"type":"tool_reference","tool_name":"other"}`),
	"a server tool added on the way":           withBlock(`{"type":"tool_addition","tool":{"type":"tool_definition","definition":{"type":"web_search_20260318","name":"w"}}}`),
	"an MCP toolset added on the way":          withBlock(`{"type":"tool_addition","tool":{"type":"mcp_toolset_reference","server_name":"w"}}`),
	"content that is a number":                 `{"model":"plain","max_tokens":10,"messages":[{"role":"user","content":5}]}`,
	"no model":                                 `{"max_tokens":10,"messages":[]}`,
	"a field on a message":                     `{"model":"plain","max_tokens":10,"messages":[{"role":"user","content":"x","attachments":[{"type":"url","url":"https://a.example"}]}]}`,
	"a message that is no object":              `{"model":"plain","max_tokens":10,"messages":["hello"]}`,
}

// unreadableRequests can be read in two ways, or in none.
var unreadableRequests = map[string]string{
	"not JSON":          `{"model":`,
	"two values":        `{} {}`,
	"a list":            `[]`,
	"not UTF-8":         "{\"model\":\"\xff\"}",
	"a key twice":       `{"model":"plain","max_tokens":10,"max_tokens":100000,"messages":[]}`,
	"an escaped key":    `{"model":"plain","max_tokens":10,"max\u005ftokens":100000,"messages":[]}`,
	"a key twice below": withBlock(`{"type":"text","type":"image","text":"x"}`),
	"too deep":          withField(`"metadata":` + strings.Repeat("[", 300) + strings.Repeat("]", 300)),
}

// TestRequestsWithoutABound goes through what the meter does not forward.
func TestRequestsWithoutABound(t *testing.T) {
	calls := map[string]string{
		"no max_tokens":               `{"model":"plain","messages":[]}`,
		"a negative max_tokens":       `{"model":"plain","max_tokens":-1,"messages":[]}`,
		"a huge max_tokens":           `{"model":"plain","max_tokens":9223372036854775807,"messages":[]}`,
		"max_tokens with an exponent": `{"model":"plain","max_tokens":1e3,"messages":[]}`,
		"max_tokens as text":          `{"model":"plain","max_tokens":"10","messages":[]}`,
		"stream as text":              withField(`"stream":"yes"`),
	}
	maps.Copy(calls, refusedRequests)
	for name, body := range calls {
		_, err := parseRequest([]byte(body))
		if !errors.As(err, new(refused)) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, body := range unreadableRequests {
		if _, err := parseRequest([]byte(body)); !errors.Is(err, errJSON) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Another case is another key to the provider, so it is an unknown field.
	if _, err := parseRequest([]byte(withField(`"Max_Tokens":5`))); !errors.As(err, new(refused)) {
		t.Errorf("Max_Tokens: %v", err)
	}
}

// TestClaudeCodesRequest is the shape of a request that Claude Code sent, with
// its texts cut short.
func TestClaudeCodesRequest(t *testing.T) {
	r, err := parseRequest([]byte(`{"model":"plain","max_tokens":32000,
		"messages":[
			{"role":"user","content":[{"type":"text","text":"a reminder"},{"type":"text","text":"say done"}]},
			{"role":"system","content":[{"type":"text","text":"b","cache_control":{"type":"ephemeral"}}],"output_config":{"effort":"medium"}},
			{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"abcd"},{"type":"tool_use","id":"t","name":"Bash","input":{"command":"ls"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"x","is_error":false}]}],
		"system":[{"type":"text","text":"c"},{"type":"text","text":"d","cache_control":{"type":"ephemeral"}}],
		"tools":[{"name":"Bash","description":"run","input_schema":{"type":"object","properties":{"command":{"type":"string"}}}},
			{"name":"Later","description":"later","input_schema":{"type":"object"},"defer_loading":true}],
		"metadata":{"user_id":"u"},"thinking":{"type":"adaptive","display":"omitted"},
		"context_management":{"edits":[{"type":"clear_thinking_20251015","keep":"all"}]},
		"output_config":{"effort":"medium"},"stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if !r.stream || r.model != "plain" || r.maxTokens != 32_000 || r.class != cacheWrite5m || r.fast || !r.usOnly || r.mustCount {
		t.Errorf("read as %+v", *r)
	}
	count := string(r.countBody())
	for _, field := range []string{"max_tokens", "stream", "metadata"} {
		if strings.Contains(count, `"`+field+`"`) {
			t.Errorf("the token count asks with %s: %s", field, count)
		}
	}
	if _, err := parseJSON([]byte(count)); err != nil || !strings.Contains(count, `"context_management":{"edits"`) || !strings.Contains(count, `"messages":[`) {
		t.Errorf("the token count asks with %s", count)
	}
}

func TestCacheClass(t *testing.T) {
	for control, want := range map[string]inputClass{
		`null`:                            noCacheWrite,
		`{"type":"ephemeral"}`:            cacheWrite5m,
		`{"type":"ephemeral","ttl":"5m"}`: cacheWrite5m,
		`{"type":"ephemeral","ttl":"1h"}`: cacheWrite1h,
		`{"type":"ephemeral","ttl":"9d"}`: cacheWrite1h,
		`"always"`:                        cacheWrite1h,
	} {
		for _, body := range []string{withField(`"cache_control":` + control), withBlock(`{"type":"text","text":"x","cache_control":` + control + `}`)} {
			r, err := parseRequest([]byte(body))
			if err != nil || r.class != want {
				t.Errorf("%s: class %v, %v, want %v", control, r.class, err, want)
			}
		}
	}
}

// TestPromptBound checks the cases where the size of the request is not a
// bound of its tokens.
func TestPromptBound(t *testing.T) {
	bound := func(body string) *request {
		t.Helper()
		r, err := parseRequest([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	text := func(s string) int64 { return bound(withBlock(fmt.Sprintf(`{"type":"text","text":"%s"}`, s))).prompt }
	base := text("")
	if got := text(strings.Repeat("a", 1000)) - base; got < 1000 {
		t.Errorf("a thousand letters count as %d", got)
	}
	// One character of three bytes that normalisation turns into 33.
	for _, s := range []string{"\ufdfa", `\ufdfa`} {
		if got := text(strings.Repeat(s, 100)) - base; got < 3300 {
			t.Errorf("a hundred times %s count as %d", s, got)
		}
	}
	number := func(n string) int64 {
		return bound(withBlock(`{"type":"tool_use","id":"1","name":"look","input":{"n":` + n + `}}`)).prompt
	}
	if number("1e15")-number("0") < 0 || number("1e15") < base+18 {
		t.Error("a number with an exponent counts by its own length only")
	}
	small := bound(withBlock(`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}`))
	large := bound(withBlock(`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + strings.Repeat("A", 1<<20) + `"}}`))
	if small.prompt-base < 4784 || large.prompt != small.prompt || small.mustCount {
		t.Errorf("a small image counts as %d, a large one as %d", small.prompt-base, large.prompt-base)
	}
	if !bound(withBlock(`{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"AAAA"}}`)).mustCount {
		t.Error("a PDF is bounded by its size")
	}
	if !bound(withBlock(`{"type":"document","citations":{"enabled":true},"source":{"type":"text","data":"a. b."}}`)).mustCount {
		t.Error("a document with citations is bounded by its size")
	}
	// A reference is short, and the provider writes the tool out in its place.
	tool := `{"name":"big","description":"` + strings.Repeat("d", 10_000) + `","input_schema":{},"defer_loading":true}`
	refs := func(n int) int64 {
		return bound(`{"model":"plain","max_tokens":1,"tools":[` + tool + `],"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"1","content":[` +
			strings.TrimSuffix(strings.Repeat(`{"type":"tool_reference","tool_name":"big"},`, n), ",") + `]}]}]}`).prompt
	}
	if got := refs(3) - refs(0); got < 30_000 {
		t.Errorf("three references to a tool of 10,000 bytes count as %d", got)
	}
}

// FuzzParseJSON holds the meter's own reader against encoding/json.
func FuzzParseJSON(f *testing.F) {
	for _, s := range []string{`{"a":[1,2.5e3,{"b":null}],"c":"\u00e9\"\\"}`, `[]`, ` { "x" : true , "y" : [ ] } `, `"`, `{"a":1,"a":2}`, `-0`, `[1,]`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		v, err := parseJSON(in)
		if err != nil {
			return
		}
		if got, want := string(v.raw), strings.Trim(string(in), " \t\r\n"); got != want {
			t.Fatalf("read %q of %q", got, want)
		}
		if v.tokens() < 0 {
			t.Fatal("a negative bound")
		}
	})
}
