package plan

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestClaudeCode has a real Claude Code work for the host, with a made-up login
// and a provider on this machine. It runs only when PLAN_TEST_CLAUDE names the
// program, because it depends on what is installed, and only without a network:
// the program also finds logins that it was not given. For the same reason hide
// the homes of the machine:
//
//	go test -c -trimpath -o /tmp/plan.test ./internal/runner/plan
//	cd internal/runner/plan; claude=$(realpath "$(command -v claude)")
//	unshare --net --mount sh -c "ip link set lo up; mount -t tmpfs none /root; mount -t tmpfs none /home;
//	  PLAN_TEST_CLAUDE=$claude /tmp/plan.test -test.v -test.run TestClaudeCode"
func TestClaudeCode(t *testing.T) {
	program := os.Getenv("PLAN_TEST_CLAUDE")
	if program == "" {
		t.Skip("PLAN_TEST_CLAUDE is not set")
	}
	all, err := net.Interfaces()
	if err != nil || slices.ContainsFunc(all, func(i net.Interface) bool { return i.Flags&net.FlagLoopback == 0 && i.Flags&net.FlagUp != 0 }) {
		t.Fatalf("this machine has a network: %v, %v", all, err)
	}
	for _, home := range []string{"/home", "/root"} {
		if in, err := os.ReadDir(home); err != nil || len(in) > 0 {
			t.Fatalf("%s is not hidden: %d entries, %v", home, len(in), err)
		}
	}
	setup := func(t *testing.T) (*bed, *provider) {
		p := &provider{t: t}
		srv := httptest.NewServer(p)
		t.Cleanup(srv.Close)
		p.at = srv.URL
		b := newBed(t)
		b.stop()
		b.program = program
		b.start()
		b.h.env = []string{"ANTHROPIC_BASE_URL=" + srv.URL}
		return b, p
	}
	call := func(tool, input string) string { return tool + " " + input }
	done := call("run", `{"command":"printf %s '{\"outcome\":\"done\",\"title\":\"Fix it\"}' >\"$WORKLODE_RESULT\""}`)

	t.Run("works", func(t *testing.T) {
		b, p := setup(t)
		b.open()
		if n := len(p.asked()); n != 1 {
			t.Errorf("the small request was %d", n)
		}
		p.follow(
			call("write", `{"path":"a.txt","content":"one\ntwo\n"}`),
			call("edit", `{"path":"a.txt","old":"two","new":"three"}`),
			call("run", `{"command":"cat a.txt; env | grep -c OAUTH; seq 9000"}`),
			call("run", `{"command":"git add -A && git commit -qm 'Fix it'"}`),
			done)
		tree := b.agent(5, 5_000_000, "not a script")
		if s := b.ended(5); s.Result == nil || s.Result.Outcome != model.AgentDone {
			t.Fatalf("the result is %+v", s.Result)
		}
		if got := read(t, filepath.Join(tree, "a.txt")); got != "one\nthree\n" {
			t.Errorf("a.txt = %q", got)
		}
		asked := p.asked()[1:]
		for i, q := range asked {
			if !slices.Equal(q.tools, slices.Sorted(slices.Values(toolNames()))) || !strings.Contains(q.system, "The repository is in a sandbox on another machine") {
				t.Errorf("request %d offers %v, and begins with %.300q", i, q.tools, q.system)
			}
		}
		if last := asked[len(asked)-1]; len(asked) != 6 || !strings.Contains(last.all, `one\nthree\n0\n1\n2\n`) || !strings.Contains(last.all, "Some of it is left out here") {
			t.Errorf("%d requests, the last\n%.3000s", len(asked), last.all)
		}
		if u, want := b.h.Usage(5), int64(6*(100*5+2000*10+3000/2+50*25)); u.SpentMicros != want || u.Stopped != "" {
			t.Errorf("Usage = %+v, want %d", u, want)
		}
		if n := len(b.reported()); n != 2 {
			t.Errorf("the session was reported %d times", n)
		}
	})
	t.Run("goes on", func(t *testing.T) {
		b, p := setup(t)
		b.open()
		p.follow(call("run", `{"command":"echo 1 >>a.txt; sleep 30"}`), call("run", `{"command":"echo 2 >>a.txt; git add -A; git commit -qm Count"}`), done)
		tree := b.agent(5, 5_000_000, "not a script")
		b.wait("a command runs", func() bool { _, err := os.Stat(filepath.Join(tree, "a.txt")); return err == nil })
		b.h.Pause()
		if n := len(p.asked()); n != 2 {
			t.Errorf("the provider was asked %d times, and once more after the cut", n)
		}
		b.stop()
		b.start()
		b.h.env = []string{"ANTHROPIC_BASE_URL=" + p.at}
		if _, err := b.h.Open(5, 5_000_000); err != nil {
			t.Fatal(err)
		}
		b.status(5)
		b.h.Resume()
		p.limit(time.Now().Add(6 * time.Second).Truncate(time.Second))
		if s := b.ended(5); s.Result == nil {
			t.Fatal("it has no result")
		}
		if got := read(t, filepath.Join(tree, "a.txt")); got != "1\n2\n" {
			t.Errorf("a.txt = %q", got)
		}
		last := p.asked()[len(p.asked())-1].all
		if !strings.Contains(last, "You were cut off") || !strings.Contains(last, "Build the task.") {
			t.Errorf("the last request was\n%.3000s", last)
		}
		if !strings.Contains(b.said(), "the plan's 5-hour limit is reached") {
			t.Errorf("the runner said:\n%s", b.said())
		}
	})
	t.Run("a slow command", func(t *testing.T) {
		if testing.Short() {
			t.Skip("it takes five minutes")
		}
		b, p := setup(t)
		b.open()
		p.follow(call("run", `{"command":"sleep 290; echo slow >a.txt; git add -A; git commit -qm Slow; echo ready"}`), done)
		b.agent(5, 5_000_000, "not a script")
		for range 12 {
			time.Sleep(23 * time.Second)
			if s := b.status(5); !s.Alive {
				t.Fatalf("it ended early: %+v\n%s", s, b.said())
			}
		}
		if s := b.ended(5); s.Result == nil {
			t.Fatal("it has no result")
		}
		if asked := p.asked(); len(asked) != 4 || !strings.Contains(asked[2].all, "ready") {
			t.Errorf("%d requests, the last\n%.3000s", len(asked), asked[len(asked)-1].all)
		}
	})
	t.Run("another login", func(t *testing.T) {
		b, p := setup(t)
		b.h.env = append(b.h.env, "ANTHROPIC_API_KEY=sk-ant-api03-made-up")
		b.wait("it refuses", func() bool { return b.h.Plan().Stop != "" })
		if n := len(p.asked()); n != 0 {
			t.Errorf("the provider was asked %d times", n)
		}
		t.Log(b.h.Plan().Stop)
	})
	t.Run("extra usage", func(t *testing.T) {
		b, p := setup(t)
		p.headers = map[string]string{"anthropic-ratelimit-unified-overage-status": "allowed"}
		b.wait("it stops", func() bool { return b.h.Plan().Stop != "" })
		if got := b.h.Plan().Stop; !strings.Contains(got, "Extra usage is switched on") {
			t.Errorf("Stop = %q", got)
		}
	})
	t.Run("no word of extra usage", func(t *testing.T) {
		b, p := setup(t)
		p.bare = true
		b.wait("it stops", func() bool { return b.h.Plan().Stop != "" })
		if got := b.h.Plan().Stop; !strings.Contains(got, "it said nothing about extra usage") {
			t.Errorf("Stop = %q", got)
		}
	})
	t.Run("no word of extra usage to an agent", func(t *testing.T) {
		b, p := setup(t)
		b.open()
		p.set(func() { p.mute = true })
		p.follow(call("run", `{"command":"echo 1 >a.txt"}`), call("run", `{"command":"echo 2 >>a.txt; git add -A; git commit -qm Add"}`), done)
		b.agent(5, 5_000_000, "not a script")
		if s := b.ended(5); s.Result == nil {
			t.Fatal("it has no result")
		}
		if p := b.h.Plan(); p.Stop != "" || len(p.Words) != 1 || strings.Count(b.said(), "No agent goes on until Claude was asked again") != 1 {
			t.Errorf("the plan is %+v, and the runner said:\n%s", p, b.said())
		}
	})
	t.Run("an answer that breaks off", func(t *testing.T) {
		b, p := setup(t)
		b.open()
		p.follow(call("run", `{"command":"echo 1 >a.txt; git add -A; git commit -qm Add"}`), done)
		p.set(func() { p.breaks = 1 })
		b.agent(5, 5_000_000, "not a script")
		if s := b.ended(5); s.Result == nil {
			t.Fatal("it has no result")
		}
		one := int64(100*5 + 2000*10 + 3000/2)
		if u, want := b.h.Usage(5), 3*(one+50*25)+one+(2*6000/bytesPerToken+1)*25; u.SpentMicros < want || u.SpentMicros > want+one || len(p.asked()) != 5 {
			t.Errorf("Usage = %+v after %d requests, want %d", u, len(p.asked()), want)
		}
	})
	t.Run("a login directory", func(t *testing.T) {
		b, p := setup(t)
		b.stop()
		b.login = Login{Dir: filepath.Join(b.dir, "owner")}
		b.must(os.Mkdir(b.login.Dir, 0o700))
		b.must(os.WriteFile(filepath.Join(b.login.Dir, ".claude.json"), []byte(`{"oauthAccount":{"accountUuid":"11111111-1111-1111-1111-111111111111","emailAddress":"owner@made-up.example","organizationUuid":"22222222-2222-2222-2222-222222222222","planDisplayName":"Ultra"},"hasCompletedOnboarding":true}`), 0o600))
		signIn := func(kind string) {
			b.must(os.WriteFile(filepath.Join(b.login.Dir, ".credentials.json"), fmt.Appendf(nil,
				`{"claudeAiOauth":{"accessToken":%q,"refreshToken":"made-up","expiresAt":%d,"scopes":["user:inference","user:profile"],"subscriptionType":%q}}`,
				testLogin, time.Now().Add(100*24*time.Hour).UnixMilli(), kind), 0o600))
		}
		again := func() {
			b.start()
			b.h.env = []string{"ANTHROPIC_BASE_URL=" + p.at}
		}
		signIn("enterprise")
		again()
		b.wait("it refuses", func() bool { return b.h.Plan().Stop != "" })
		if got := b.h.Plan().Stop; !strings.Contains(got, `"enterprise"`) || len(p.asked()) != 0 {
			t.Errorf("Stop = %q, after %d requests", got, len(p.asked()))
		}
		b.stop()
		signIn("max")
		again()
		b.open()
		p.follow(call("run", `{"command":"echo for owner@made-up.example >a.txt; git add -A; git commit -qm Add"}`), done)
		b.agent(5, 5_000_000, "not a script")
		if s := b.ended(5); s.Result == nil {
			t.Fatal("it has no result")
		}
		if last := p.asked()[len(p.asked())-1].all; !strings.Contains(last, "email address is owner@made-up.example") {
			t.Error("Claude Code does not tell the agent the address any more; the help of --claude-dir says so")
		}
		if log := read(t, filepath.Join(b.dir, "live.log")); strings.Contains(log, "made-up.example") || !strings.Contains(log, "echo for ***") {
			t.Errorf("live.log is\n%s", log)
		}
		kept := func() []string {
			all, err := filepath.Glob(filepath.Join(b.login.Dir, "projects", "*", "*"))
			b.must(err)
			return all
		}
		if got := kept(); len(got) != 1 {
			t.Errorf("before the end of the agent there are %q", got)
		}
		b.must(b.h.Remove(t.Context(), 5))
		if got := kept(); len(got) != 0 {
			t.Errorf("after it there are %q", got)
		}
	})
	t.Run("a login that is refused", func(t *testing.T) {
		b, p := setup(t)
		p.status = http.StatusUnauthorized
		b.wait("it stops", func() bool { return b.h.Plan().Stop != "" })
		if got := b.h.Plan().Stop; !strings.Contains(got, "Claude refuses the login") {
			t.Errorf("Stop = %q", got)
		}
	})
	// The program asks for an organization's settings only at the provider's own
	// address, and writes down the answer.
	const nothing = `{"type":"error","error":{"type":"not_found_error","message":"Not found"}}`
	sent := func(settings string) string {
		return `{"uuid":"11111111-1111-4111-8111-111111111111","checksum":"sha256:0","settings":` + settings + `}`
	}
	for _, c := range []struct {
		name     string
		settings reply
		limits   reply // what an organization does not allow
		stops    bool
	}{
		{"no settings, not found", reply{404, nothing}, reply{404, nothing}, false},
		{"no settings, no content", reply{204, ""}, reply{404, nothing}, false},
		{"no settings, empty", reply{200, sent("{}")}, reply{200, `{"restrictions":{}}`}, false},
		{"settings", reply{200, sent(`{"cleanupPeriodDays":7}`)}, reply{404, nothing}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, p := setup(t)
			p.others = map[string]reply{"/api/claude_code/settings": c.settings, "/api/claude_code/policy_limits": c.limits}
			b.h.env = direct(t, p)
			b.wait("it answers", func() bool { s := b.h.Plan(); return !s.Away || s.Stop != "" })
			if got := b.h.Plan().Stop; strings.Contains(got, "An organization has sent") != c.stops || c.stops == (got == "") {
				t.Fatalf("Stop = %q", got)
			}
			if c.stops {
				return
			}
			p.follow(call("run", `{"command":"echo 1 >a.txt; git add -A; git commit -qm Add; sleep 30"}`), done)
			tree := b.agent(5, 5_000_000, "not a script")
			b.wait("a command runs", func() bool { _, err := os.Stat(filepath.Join(tree, "a.txt")); return err == nil })
			// The second start finds what the first has written down.
			b.h.Pause()
			b.h.Resume()
			if s := b.ended(5); s.Result == nil {
				t.Fatalf("it has no result, and Stop = %q", b.h.Plan().Stop)
			}
			if got := read(t, filepath.Join(b.dir, "plan", "5", "config", "remote-settings.json")); got != "{}" {
				t.Errorf("the program wrote %q", got)
			}
		})
	}
}

// direct has the program take h for the provider's own address, by way of a
// proxy. It returns the environment for that.
func direct(t *testing.T, h http.Handler) []string {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const host = "api.anthropic.com"
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{host}, IsCA: true, BasicConstraintsValid: true, NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, key.Public(), key)
	must(err)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	must(os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != host+":443" {
			t.Errorf("the program wants to %s %s", r.Method, r.Host)
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		there, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Error(err)
			return
		}
		defer there.Close()
		here, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer here.Close()
		io.WriteString(here, "HTTP/1.1 200 OK\r\n\r\n")
		go func() { io.Copy(there, here); there.Close() }()
		io.Copy(here, there)
	}))
	t.Cleanup(proxy.Close)
	return []string{"HTTPS_PROXY=" + proxy.URL, "NODE_EXTRA_CA_CERTS=" + ca}
}

type reply struct {
	status int
	body   string
}

// provider answers for the model, one step of a script after the other.
type provider struct {
	t       *testing.T
	at      string
	headers map[string]string
	status  int
	bare    bool             // no word about the plan
	mute    bool             // the same for agents alone
	others  map[string]reply // by path, for what is not for the model
	breaks  int              // so many answers with tools break off after 6000 bytes of text and a signature as long

	mu     sync.Mutex
	steps  []string
	until  time.Time
	pasked []question
}

type question struct {
	tools       []string
	system, all string
}

func (p *provider) follow(steps ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.steps = steps
}

func (p *provider) limit(until time.Time) { p.set(func() { p.until = until }) }

func (p *provider) set(change func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change()
}

func (p *provider) asked() []question {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.pasked)
}

func (p *provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	defer p.mu.Unlock()
	if a, ok := p.others[r.URL.Path]; ok {
		w.Header().Set("Request-Id", "req_011CSHoEeqs5C35K2UUqR7Fy") // without it a 404 is not taken for the provider's
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(a.status)
		io.WriteString(w, a.body)
		return
	}
	if got := r.Header.Get("Authorization"); r.URL.Path != "/v1/messages" || got != "Bearer "+testLogin {
		if r.Method != http.MethodHead {
			p.t.Errorf("%s %s, with a login of %d characters", r.Method, r.URL, len(got))
		}
		http.Error(w, `{"type":"error","error":{"type":"not_found_error","message":"no"}}`, http.StatusNotFound)
		return
	}
	var q struct {
		Model    string
		System   json.RawMessage
		Tools    []struct{ Name string }
		Messages []struct{ Content json.RawMessage }
	}
	if err := json.Unmarshal(body, &q); err != nil {
		p.t.Error(err)
	}
	asked := question{system: string(q.System), all: string(body)}
	for _, tool := range q.Tools {
		// The program adds this one so that the provider keeps a cache. It does
		// nothing, and the program does not list it either.
		if tool.Name != "DeferredToolPlaceholder" {
			asked.tools = append(asked.tools, tool.Name)
		}
	}
	slices.Sort(asked.tools)
	p.pasked = append(p.pasked, asked)

	reset, state := time.Now().Add(2*time.Hour), "allowed"
	if time.Now().Before(p.until) {
		reset, state = p.until, "rejected"
	}
	for name, value := range map[string]string{
		"status": state, "representative-claim": "five_hour", "reset": fmt.Sprint(reset.Unix()), "overage-status": "rejected",
		"overage-disabled-reason": "org_level_disabled", "5h-utilization": "0.4", "5h-reset": fmt.Sprint(reset.Unix()), "5h-status": state,
	} {
		if !p.bare && (!p.mute || len(q.Tools) == 0) {
			w.Header().Set("anthropic-ratelimit-unified-"+name, value)
		}
	}
	for name, value := range p.headers {
		w.Header().Set(name, value)
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case p.status != 0:
		w.WriteHeader(p.status)
		io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"OAuth token is not valid"}}`)
		return
	case state == "rejected":
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"This request would exceed your account's rate limit."}}`)
		return
	}
	results := 0
	for _, m := range q.Messages {
		results += strings.Count(string(m.Content), `"type":"tool_result"`)
	}
	block, delta, why := `{"type":"text","text":""}`, `{"type":"text_delta","text":"ready"}`, "end_turn"
	if len(q.Tools) > 0 && results < len(p.steps) {
		tool, input, _ := strings.Cut(p.steps[results], " ")
		partial, _ := json.Marshal(input)
		block = fmt.Sprintf(`{"type":"tool_use","id":"toolu_%d","name":"mcp__task__%s","input":{}}`, results, tool)
		delta, why = fmt.Sprintf(`{"type":"input_json_delta","partial_json":%s}`, partial), "tool_use"
	}
	w.Header().Set("Content-Type", "text/event-stream")
	const used = `"input_tokens":100,"cache_creation_input_tokens":2000,"cache_read_input_tokens":3000,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":2000}`
	whole := len(q.Tools) == 0 || p.breaks == 0
	events := [][2]string{
		{"message_start", fmt.Sprintf(`"message":{"id":"msg_%d","type":"message","role":"assistant","model":%q,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{%s,"output_tokens":1}}`, time.Now().UnixNano(), q.Model, used)},
		{"content_block_start", `"index":0,"content_block":` + block},
		{"content_block_delta", `"index":0,"delta":` + delta},
		{"content_block_stop", `"index":0`},
		{"message_delta", fmt.Sprintf(`"delta":{"stop_reason":%q,"stop_sequence":null},"usage":{"output_tokens":50}`, why)},
		{"message_stop", `"z":0`},
	}
	if !whole {
		p.breaks--
		events = append(events[:1:1], [][2]string{
			{"content_block_start", `"index":0,"content_block":{"type":"thinking","thinking":"","signature":""}`},
			{"content_block_delta", `"index":0,"delta":{"type":"signature_delta","signature":"` + strings.Repeat("c2ln", 1500) + `"}`},
			{"content_block_stop", `"index":0`},
			{"content_block_start", `"index":1,"content_block":{"type":"text","text":""}`},
			{"content_block_delta", `"index":1,"delta":{"type":"text_delta","text":"` + strings.Repeat("word ", 1200) + `"}`},
		}...)
	}
	for _, e := range events {
		fmt.Fprintf(w, "event: %s\ndata: {\"type\":%q,%s}\n\n", e[0], e[0], e[1])
	}
	if !whole {
		w.(http.Flusher).Flush()
		time.Sleep(200 * time.Millisecond) // the program shows only what it has read
		panic(http.ErrAbortHandler)        // the connection is gone
	}
}
