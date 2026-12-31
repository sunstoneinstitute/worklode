package plan

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// What the provider says of extra usage, in the words that Claude Code passes
// on. Whatever nobody knows is not taken for off.
func TestExtra(t *testing.T) {
	for said, want := range map[string]extra{
		`{"status":"allowed","overageStatus":"rejected","overageDisabledReason":"org_level_disabled"}`:       extraOff,
		`{"status":"allowed","overageStatus":"rejected","overageDisabledReason":"overage_not_provisioned"}`:  extraOff,
		`{"status":"allowed","overageStatus":"allowed"}`:                                                     extraOn,
		`{"status":"allowed","overageStatus":"allowed_warning"}`:                                             extraOn,
		`{"status":"allowed","overageStatus":"rejected","overageDisabledReason":"out_of_credits"}`:           extraOn,
		`{"status":"allowed","overageStatus":"rejected","overageDisabledReason":"org_level_disabled_until"}`: extraOn,
		`{"status":"allowed","overageStatus":"rejected","overageDisabledReason":"no_limits_configured"}`:     extraUnknown,
		`{"status":"allowed","overageStatus":"rejected","overageDisabledReason":"a reason that is new"}`:     extraUnknown,
		`{"status":"allowed","overageDisabledReason":"org_level_disabled"}`:                                  extraUnknown,
		`{"status":"allowed","overageEnabled":true}`:                                                         extraOn,
		`{"status":"allowed","overageEnabled":false}`:                                                        extraOff,
		`{"status":"allowed"}`:                                                                                                    extraUnknown,
		`{"status":"allowed","isUsingOverage":false}`:                                                                             extraUnknown,
		`{"status":"allowed","overageStatus":"rejected"}`:                                                                         extraUnknown,
		`{"status":"allowed","overageStatus":"rejected","overageDisabledReason":"fetch_error"}`:                                   extraUnknown,
		`{"status":"allowed","overageStatus":"allowed","isUsingOverage":true}`:                                                    extraBilled,
		`{"status":"allowed","overageStatus":"rejected","overageInUse":true}`:                                                     extraBilled,
		`{"status":"allowed_warning","rateLimitType":"overage"}`:                                                                  extraBilled,
		`{"status":"rejected","rateLimitType":"overage","overageDisabledReason":"org_level_disabled","overageStatus":"rejected"}`: extraOff,
	} {
		var l limitInfo
		if err := json.Unmarshal([]byte(said), &l); err != nil {
			t.Fatal(err)
		}
		if got := l.extra(); got != want {
			t.Errorf("%s = %d, want %d", said, got, want)
		}
	}
}

func TestOffers(t *testing.T) {
	say := func(change func(*event)) string {
		var e event
		if err := json.Unmarshal([]byte(`{"type":"system","subtype":"init","mcp_servers":[{"name":"task","status":"connected"}]}`), &e); err != nil {
			t.Fatal(err)
		}
		e.Tools = toolNames()
		change(&e)
		return e.offers(toolNames())
	}
	if got := say(func(*event) {}); got != "" {
		t.Errorf("our own tools: %q", got)
	}
	for name, change := range map[string]func(*event){
		"a tool more": func(e *event) { e.Tools = append(e.Tools, "Bash") },
		"a tool less": func(e *event) { e.Tools = e.Tools[1:] },
		"another server": func(e *event) {
			e.MCPServers = append(e.MCPServers, e.MCPServers[0])
			e.MCPServers[1].Name = "claude.ai Mail"
		},
		"no connection": func(e *event) { e.MCPServers[0].Status = "failed" },
		"a skill":       func(e *event) { e.Skills = []string{"deploy"} },
		"a command":     func(e *event) { e.SlashCommands = []string{"compact"} },
	} {
		if say(change) == "" {
			t.Errorf("%s: it is let through", name)
		}
	}
}

func TestLoginCheck(t *testing.T) {
	dir := t.TempDir()
	for name, c := range map[string]struct {
		login Login
		ok    bool
	}{
		"a token":          {Login{Token: "sk-ant-oat01-0123456789abcdef"}, true},
		"a directory":      {Login{Dir: dir}, true},
		"nothing":          {Login{}, false},
		"both":             {Login{Token: "sk-ant-oat01-0123456789abcdef", Dir: dir}, false},
		"an API key":       {Login{Token: "sk-ant-api03-0123456789abcdef"}, false},
		"two lines":        {Login{Token: "sk-ant-oat01-01234\n56789abcdef"}, false},
		"no directory":     {Login{Dir: filepath.Join(dir, "none")}, false},
		"a relative place": {Login{Dir: "owner"}, false},
	} {
		if err := c.login.check(); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Only what one person pays for is drawn on. A token does not say what it
// belongs to.
func TestKindOfSubscription(t *testing.T) {
	token, dir := Login{Token: testLogin}, Login{Dir: "/owner"}
	named := func(l Login, name string) string {
		a := &account{SubscriptionType: name}
		if l.Token != "" {
			a.TokenSource = "CLAUDE_CODE_OAUTH_TOKEN"
		}
		return l.wrong(a)
	}
	stored := func(l Login, kind string) string { return l.notPersonal(kind, personalKinds) }
	for _, c := range []struct {
		says func(Login, string) string
		kind string
		ok   bool
	}{
		{stored, "pro", true}, {stored, "max", true},
		{stored, "team", false}, {stored, "enterprise", false}, {stored, "free", false}, {stored, "max_new", false},
		{stored, "ultra", false}, // no kind that Claude Code knows: it stores an Ultra login as max
		{named, "Claude Pro", true}, {named, "Claude Max", true}, {named, "Claude Ultra", true},
		{named, "Claude Team", false}, {named, "Claude Enterprise", false}, {named, "Claude subscription", false}, {named, "Claude Max for Teams", false},
	} {
		if got := c.says(dir, c.kind); (got == "") != c.ok || !c.ok && !strings.Contains(got, c.kind) {
			t.Errorf("a directory with %q: %q", c.kind, got)
		}
		if got := c.says(token, c.kind); (got == "") != c.ok {
			t.Errorf("a token with %q: %q", c.kind, got)
		}
	}
	for _, says := range []func(Login, string) string{stored, named} {
		if got := says(dir, ""); !strings.Contains(got, "it does not say what kind of subscription it has") {
			t.Errorf("a directory of which nobody says the kind: %q", got)
		}
		if got := says(token, ""); got != "" {
			t.Errorf("a token of which nobody says the kind: %q", got)
		}
	}
}

// Lines that are no events are passed over, and one without an end is not kept
// in memory.
func TestEvents(t *testing.T) {
	long := `{"type":"assistant","error":"` + strings.Repeat("x", 200_000) + `"}`
	var got []string
	err := events(strings.NewReader("warning: hello\n\n[1]\n{\"type\":\"result\"}\n"+long+"\n{\"type\":\"system\"}"), func(e event) error {
		got = append(got, e.Type)
		return nil
	})
	if err != nil || strings.Join(got, " ") != "result assistant system" {
		t.Errorf("events = %v, %v", got, err)
	}
	if err := events(endless{}, func(event) error { return nil }); err == nil || !strings.Contains(err.Error(), "a line of more than") {
		t.Errorf("a line without an end: %v", err)
	}
}

type endless struct{}

func (endless) Read(b []byte) (int, error) {
	for i := range b {
		b[i] = 'x'
	}
	return len(b), nil
}

// A sandbox is the agent's, and so is whatever it answers.
func TestUntrustedAnswers(t *testing.T) {
	call := func(script string) (toolAnswer, error) {
		return callTools(t.Context(), []string{"/bin/bash", "-c", script}, []string{"PATH=" + os.Getenv("PATH")}, []byte(`{}`))
	}
	got, err := call(`printf '{"text":"a\\u001b[31mb\\u0007\\u0000\\u202ec\\td\\r\\n\\ufffde","path":"/etc/passwd"}'`)
	if err != nil || got.Text != "a[31mbc\td\n\uFFFDe" {
		t.Errorf("got %q, %v", got.Text, err)
	}
	if got, err := call(`printf '{"text":"%0100000d"}' 0`); err != nil || len(got.Text) != maxShown+len("\n[The rest is left out.]") {
		t.Errorf("a long text: %d characters, %v", len(got.Text), err)
	}
	for name, script := range map[string]string{
		"too much": `head -c 5000000 /dev/zero | tr '\0' x`, "no JSON": "echo hello", "null": "echo null", "a list": "echo '[1]'",
		"two answers": `echo '{"text":"a"}{"text":"b"}'`, "nothing": "echo went wrong >&2; exit 3",
	} {
		if got, err := call(script); err == nil {
			t.Errorf("%s: it was taken for %+v", name, got)
		}
	}
	// It does not get to keep this machine busy for as long as a command may run.
	for name, script := range map[string]string{"an answer": "yes", "errors": "yes >&2", "no pipe signal": "trap '' PIPE; yes"} {
		began := time.Now()
		if _, err := call(script); err == nil || !strings.Contains(err.Error(), "longer than") || time.Since(began) > 5*time.Second {
			t.Errorf("%s without an end: %v after %s", name, err, time.Since(began))
		}
	}
	if _, err := call("echo went wrong >&2; exit 3"); err == nil || !strings.Contains(err.Error(), "went wrong") {
		t.Errorf("it does not say what went wrong: %v", err)
	}
}

// Everybody who wants to follow a log reads what an agent wrote, in a terminal.
func TestPrintable(t *testing.T) {
	if got := printable("a\x1b]0;t\x07b\u009bc\u2066d\u2028e\xff\n\tf"); got != "a]0;tbcde\uFFFD\n\tf" {
		t.Errorf("got %q", got)
	}
}

// The file with everybody's lines does not grow for ever, and whoever follows
// it by name goes on.
func TestLiveLog(t *testing.T) {
	dir := t.TempDir()
	w, err := newWatch(Config{Logs: filepath.Join(dir, "logs"), Live: filepath.Join(dir, "live.log"), Blank: func(s string) string { return s }, Now: time.Now, Log: func(string) {}})
	if err != nil {
		t.Fatal(err)
	}
	defer w.close()
	l := w.agent(record{Agent: 5, Task: "../../WL 7"})
	defer l.close()
	w.size = maxLiveLog + 1
	l.note("hello")
	for name, want := range map[string]int{"live.log": 1, "live.log.1": 0, "logs/______WL_7-5.log": 1} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || strings.Count(string(b), "hello") != want {
			t.Errorf("%s has %q, %v", name, b, err)
		}
	}
	l.size = maxAgentLog
	l.note("once more")
	l.note("and more")
	if b, _ := os.ReadFile(filepath.Join(dir, "logs/______WL_7-5.log")); !strings.HasSuffix(string(b), "once more\nThis log is full. The agent goes on.\n") {
		t.Errorf("the full log ends with %q", b)
	}
}

func TestMetrics(t *testing.T) {
	var none *Metrics
	none.start(startDone)
	none.answer(1)
	none.waiting(true)
	none.plan(&limitInfo{})

	reg := prometheus.NewRegistry()
	m := NewMetrics(reg)
	m.start(startLimited)
	m.answer(1500)
	m.waiting(true)
	var l limitInfo
	if err := json.Unmarshal([]byte(`{"rateLimitType":"seven_day","utilization":0.9,"unifiedWindows":{"five_hour":{"utilization":0.4},"other":{"utilization":1}}}`), &l); err != nil {
		t.Fatal(err)
	}
	m.plan(&l)
	want := `
# HELP worklode_plan_used_ratio How much of a limit of the owner's plan is used, as the provider last said, by window (5h|week|week_model).
# TYPE worklode_plan_used_ratio gauge
worklode_plan_used_ratio{window="5h"} 0.4
worklode_plan_used_ratio{window="week"} 0.9
# HELP worklode_plan_waiting 1 while no agent on the owner's plan may use the model, because a limit is reached or it does not answer.
# TYPE worklode_plan_waiting gauge
worklode_plan_waiting 1
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "worklode_plan_used_ratio", "worklode_plan_waiting"); err != nil {
		t.Error(err)
	}
	if got := testutil.ToFloat64(m.listed); got != 1500 {
		t.Errorf("the list price is %v", got)
	}
	if n := testutil.CollectAndCount(m.starts); n != len(allStarts) || len(startOutcomes) != len(allStarts) {
		t.Errorf("%d outcomes are there", n)
	}
}
