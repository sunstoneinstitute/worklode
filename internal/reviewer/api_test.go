package reviewer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// say writes a model's turn in the format of url, calling the given tool.
func say(chat bool, name, args string) string {
	if chat {
		calls, _ := json.Marshal([]any{map[string]any{"id": "c1", "type": "function", "function": map[string]string{"name": name, "arguments": args}, "extra_content": "signed"}})
		if name == "" {
			calls = []byte("null")
		}
		return fmt.Sprintf(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","tool_calls":%s}}],
			"usage":{"prompt_tokens":1000000,"completion_tokens":1,"total_tokens":1100000,"prompt_tokens_details":{"cached_tokens":500000}}}`, calls)
	}
	item, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "c1", "name": name, "arguments": args})
	if name == "" {
		item = []byte(`{"type":"message"}`)
	}
	return fmt.Sprintf(`{"status":"completed","output":[{"type":"reasoning","encrypted_content":"signed"},%s],
		"usage":{"input_tokens":1000000,"input_tokens_details":{"cached_tokens":500000,"cache_write_tokens":100000},"output_tokens":100000}}`, item)
}

const goodAnswer = `{"summary":"S","findings":[],"needs_person":[]}`

// runScript runs one agent against a vendor that answers with turns in order, and
// returns what it was sent.
func runScript(t *testing.T, chatFormat bool, turns ...string) (answer, []string, error) {
	t.Helper()
	old := apiRetryWait
	apiRetryWait = func(int) time.Duration { return 0 }
	t.Cleanup(func() { apiRetryWait = old })
	var mu sync.Mutex
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, string(body))
		if r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("signed in as %q", r.Header.Get("Authorization"))
		}
		turn := turns[min(len(sent), len(turns))-1]
		if turn == "cut" {
			w.Header().Set("Content-Length", "100")
			io.WriteString(w, "{")
			return
		}
		if status, msg, ok := strings.Cut(turn, "!"); ok && len(status) == 3 {
			w.Header().Set("Retry-After", "0")
			var n int
			fmt.Sscan(status, &n)
			http.Error(w, msg, n)
			return
		}
		io.WriteString(w, turn)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("K", "k")
	m := apiModel{url: srv.URL, keyEnv: "K", wire: newResponses, input: 2, cached: 1, cacheWrite: 4, output: 10}
	if chatFormat {
		m.wire = newChat
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ans, err := runAPI(t.Context(), m, Options{Model: "m", Effort: "high"}, dir, "SYSTEM", "PROMPT", schema)
	srv.Close()
	mu.Lock()
	defer mu.Unlock()
	return ans, sent, err
}

// TestAPIAgent: both formats read a file, are held to the answer's schema, and
// are charged for every turn.
func TestAPIAgent(t *testing.T) {
	for _, chatFormat := range []bool{false, true} {
		t.Run(fmt.Sprintf("chat=%v", chatFormat), func(t *testing.T) {
			ans, sent, err := runScript(t, chatFormat,
				say(chatFormat, "read_file", `{"path":"a.go"}`),
				"429!busy", "503!busy", "429!busy", "429!busy", "429!busy", "429!busy", "429!busy", "429!busy",
				say(chatFormat, "", ""),
				say(chatFormat, answerTool, `{"summary":"S","needs_person":[]}`),
				say(chatFormat, answerTool, goodAnswer))
			if err != nil || string(ans.output) != goodAnswer {
				t.Fatalf("answer = %s, %v", ans.output, err)
			}
			sent = slices.Compact(sent) // a try again sends the same
			if len(sent) != 4 {
				t.Fatalf("%d different requests, want 4", len(sent))
			}
			for i, want := range map[int][]string{0: {"SYSTEM", "PROMPT", "read_file", "search", `"high"`}, 1: {"package needle", "signed"}, 2: {"Call the answer tool"}, 3: {".findings is missing"}} {
				for _, w := range want {
					if !strings.Contains(sent[i], w) {
						t.Errorf("request %d lacks %q: %s", i, w, sent[i])
					}
				}
			}
			// 4 answered turns, each 1M tokens in and 0.1M out.
			want := 4 * (0.4*2 + 0.5*1 + 0.1*4 + 0.1*10)
			if chatFormat {
				want = 4 * (0.5*2 + 0.5*1 + 0.1*10)
			}
			if math.Abs(ans.cost-want) > 1e-9 {
				t.Errorf("cost = %v, want %v", ans.cost, want)
			}
		})
	}
}

// TestAPIAgentFails: no answer is an error, never an empty review.
func TestAPIAgentFails(t *testing.T) {
	for _, tc := range []struct {
		name  string
		turns []string
		sent  int
		want  string
	}{
		{"refused", []string{"401!no key"}, 1, "status 401: no key"},
		{"down for good", []string{"503!down"}, maxAPITries, "status 503"},
		{"out of credit", []string{"429!insufficient_quota"}, 1, "status 429"},
		{"always cut off on the way", []string{"cut"}, maxAPITries, "cut off"},
		{"never answers", []string{say(false, "", "")}, maxBadAnswers, "no usable answer"},
		{"answers badly", []string{say(false, answerTool, `{"summary":"S","findings":null,"needs_person":[]}`)}, maxBadAnswers, "no usable answer"},
		{"reads for ever", []string{say(false, "read_file", `{"path":"a.go"}`)}, maxTurns, "no usable answer"},
		{"cut off", []string{`{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}`}, 1, "max_output_tokens"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ans, sent, err := runScript(t, false, tc.turns...)
			if lost := tc.turns[0] == "cut"; lost != (ans.cost > 0) && !strings.HasPrefix(tc.turns[0], "{") {
				t.Errorf("cost = %v", ans.cost)
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || ans.output != nil {
				t.Errorf("answer = %s, %v, want an error with %q", ans.output, err, tc.want)
			}
			if len(sent) != tc.sent {
				t.Errorf("%d requests, want %d", len(sent), tc.sent)
			}
		})
	}
	_, sent, _ := runScript(t, false, say(false, "read_file", `{"path":"a.go"}`))
	if last := sent[len(sent)-1]; !strings.Contains(last, `"tool_choice":{"name":"answer"`) {
		t.Error("the last turn may still call another tool")
	}
}

// TestAPIAgentStops: a cancelled review ends at once and says so.
func TestAPIAgentStops(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "busy", http.StatusTooManyRequests) }))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	t.Setenv("K", "k")
	m := apiModel{url: srv.URL, keyEnv: "K", wire: newChat}
	if _, err := runAPI(ctx, m, Options{}, t.TempDir(), "S", "P", schema); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errBusy) {
		t.Errorf("err = %v, want the time limit and why it was hit", err)
	}
}

// TestAPINeedsKey: a missing key is named at once, before anything is sent.
func TestAPINeedsKey(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	var spent float64
	_, err := Review(t.Context(), Change{Diff: "x", Tree: t.TempDir()}, Options{Spent: func(usd float64) { spent += usd }})
	if err == nil || !strings.Contains(err.Error(), "OPENAI_API_KEY") || spent != 0 {
		t.Errorf("err = %v, spent %v", err, spent)
	}
}

func TestRetryAfter(t *testing.T) {
	for v, want := range map[string]time.Duration{"": 0, "soon": 0, "-5": 0, "300": 5 * time.Minute, time.Now().Add(time.Hour).UTC().Format(http.TimeFormat): time.Hour} {
		if got := retryAfter(http.Header{"Retry-After": {v}}); (got - want).Abs() > 2*time.Second {
			t.Errorf("Retry-After %q = %v, want %v", v, got, want)
		}
	}
}

func TestAPICost(t *testing.T) {
	m := apiModel{input: 2, cached: 1, cacheWrite: 4, output: 10, longFrom: 100, longInput: 2, longOutput: 1.5}
	short, long := m.cost(usage{input: 100, output: 10}), m.cost(usage{input: 200, cached: 100, output: 10})
	if math.Abs(short-300e-6) > 1e-12 || math.Abs(long-750e-6) > 1e-12 {
		t.Errorf("cost = %v and %v", short, long)
	}
}

// TestSchemaCheck: the embedded schemas use only what the check understands.
func TestSchemaCheck(t *testing.T) {
	var walk func(at string, n any)
	walk = func(at string, n any) {
		m, ok := n.(map[string]any)
		if !ok {
			return
		}
		for k, v := range m {
			if !slices.Contains([]string{"type", "properties", "items", "required", "enum", "minimum", "maximum", "description"}, k) {
				t.Errorf("%s: schemaNode does not check %q", at, k)
			}
			switch k {
			case "properties":
				for name, sub := range v.(map[string]any) {
					walk(at+"."+name, sub)
				}
			case "items":
				walk(at+"[]", v)
			}
		}
	}
	for _, s := range []string{schema, weighSchema} {
		var n any
		if err := json.Unmarshal([]byte(s), &n); err != nil {
			t.Fatal(err)
		}
		walk("", n)
	}
	var n schemaNode
	if err := json.Unmarshal([]byte(schema), &n); err != nil {
		t.Fatal(err)
	}
	finding := `{"file":"a","line":1,"title":"t","detail":"d","failure":"f","severity":"%s","confidence":0.5}`
	for raw, want := range map[string]string{
		goodAnswer: "",
		`{"summary":"S","needs_person":[],"findings":[` + fmt.Sprintf(finding, "blocker") + `]}`:                                  "",
		`{"summary":"S","needs_person":[],"findings":[` + fmt.Sprintf(finding, "major") + `]}`:                                    ".findings[0].severity must be one of",
		`{"summary":"S","needs_person":[],"findings":[],"Findings":[]}`:                                                           ".Findings is not a field",
		`{"summary":"S","needs_person":[],"findings":[{}],"findings":[]}`:                                                         "gives a field twice",
		`{"summary":"S","needs_person":[],"findings":[` + strings.Replace(fmt.Sprintf(finding, "blocker"), "0.5", "50", 1) + `]}`: ".findings[0].confidence must be from 0 to 1",
		`{"summary":"S","needs_person":[],"findings":[{}]}`:                                                                       ".findings[0].file is missing",
		`{"summary":"S","needs_person":[],"findings":"none"}`:                                                                     ".findings must be of type array",
		`[]`: "it must be of type object",
	} {
		if err := n.check("", []byte(raw)); (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("check(%s) = %v, want %q", raw, err, want)
		}
	}
}
