package plan

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	maxAgentLog = 32 << 20 // of one agent
	maxLiveLog  = 32 << 20 // before the file is put aside
	// Of what goes into a log at once: of what an agent says, and of a tool's
	// answer.
	maxSaid     = 4000
	answerLines = 12
)

// watch writes what a person can follow: a file for each agent, and one with
// the lines of all. Nothing else reads them, and the night goes on without.
type watch struct {
	cfg  Config
	mu   sync.Mutex
	live *os.File
	size int64
}

func newWatch(cfg Config) (*watch, error) {
	if err := os.MkdirAll(cfg.Logs, 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(cfg.Live), 0o700); err != nil {
		return nil, err
	}
	w := &watch{cfg: cfg}
	return w, w.open()
}

func (w *watch) open() (err error) {
	if w.live, err = os.OpenFile(w.cfg.Live, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err != nil {
		return err
	}
	info, err := w.live.Stat()
	if err == nil {
		w.size = info.Size()
	}
	return err
}

func (w *watch) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.live != nil {
		w.live.Close()
		w.live = nil
	}
}

func (w *watch) all(text string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.live == nil {
		return
	}
	if w.size > maxLiveLog {
		w.live.Close()
		w.live = nil
		if os.Rename(w.cfg.Live, w.cfg.Live+".1") != nil || w.open() != nil {
			return
		}
	}
	n, _ := io.WriteString(w.live, text)
	w.size += int64(n)
}

// agentLog is the readable log of one agent. A nil one writes nothing.
type agentLog struct {
	w    *watch
	name string
	f    *os.File
	size int64
}

func (w *watch) agent(r record) *agentLog {
	l := &agentLog{w: w, name: strings.Map(fileName, r.Task)}
	name := filepath.Join(w.cfg.Logs, fmt.Sprintf("%s-%d.log", l.name, r.Agent))
	f, err := os.OpenFile(name, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		w.cfg.Log("the readable log of an agent: " + err.Error())
		return l
	}
	l.f = f
	if info, err := f.Stat(); err == nil {
		l.size = info.Size()
	}
	return l
}

func fileName(c rune) rune {
	if c == '-' || c == '_' || c < 128 && (unicode.IsLetter(c) || unicode.IsDigit(c)) {
		return c
	}
	return '_'
}

func (l *agentLog) close() {
	if l != nil && l.f != nil {
		l.f.Close()
	}
}

// add writes text with a sign before its first line and the time before each.
func (l *agentLog) add(sign, text string) {
	if l == nil {
		return
	}
	text = strings.TrimRight(printable(l.w.cfg.Blank(text)), "\n ")
	if text == "" {
		return
	}
	if r := []rune(text); len(r) > maxSaid {
		text = string(r[:maxSaid]) + " …"
	}
	at := l.w.cfg.Now().Local().Format(time.TimeOnly)
	var own, all strings.Builder
	for _, line := range strings.Split(text, "\n") {
		fmt.Fprintf(&own, "%s %s %s\n", at, sign, line)
		fmt.Fprintf(&all, "%s %-10s %s %s\n", at, l.name, sign, line)
		sign = strings.Repeat(" ", len([]rune(sign)))
	}
	l.w.all(all.String())
	if l.f == nil || l.size > maxAgentLog {
		return
	}
	n, _ := io.WriteString(l.f, own.String())
	if l.size += int64(n); l.size > maxAgentLog {
		_, _ = io.WriteString(l.f, "This log is full. The agent goes on.\n")
	}
}

// note writes what the runner has to say.
func (l *agentLog) note(text string) { l.add("--", text) }

// event writes what the agent said and did.
func (l *agentLog) event(e event) {
	if l == nil {
		return
	}
	var parts []struct {
		Type    string          `json:"type"`
		Text    string          `json:"text"`
		Name    string          `json:"name"`
		Input   json.RawMessage `json:"input"`
		Content json.RawMessage `json:"content"`
		IsError bool            `json:"is_error"`
	}
	if json.Unmarshal(e.Message.Content, &parts) != nil {
		return
	}
	for _, p := range parts {
		switch {
		case p.Type == "text" && e.Type == "assistant":
			l.add("  ", p.Text)
		case p.Type == "tool_use":
			l.add(" >", strings.TrimPrefix(p.Name, "mcp__"+serverName+"__")+" "+inputText(p.Input))
		case p.Type == "tool_result":
			sign := " ="
			if p.IsError {
				sign = " !"
			}
			l.add(sign, firstLines(resultText(p.Content), answerLines))
		}
	}
}

// inputText shows a tool's input: each string as it is, the rest as JSON.
func inputText(raw json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return string(raw)
	}
	var b strings.Builder
	for _, name := range []string{"command", "path", "pattern", "old", "new", "content"} {
		v, ok := m[name]
		if !ok {
			continue
		}
		delete(m, name)
		if s, ok := v.(string); ok {
			if name == "old" || name == "new" || name == "content" {
				s = "\n" + name + ": " + firstLines(s, answerLines)
			}
			b.WriteString(s + " ")
		} else {
			fmt.Fprintf(&b, "%v ", v)
		}
	}
	if len(m) > 0 {
		rest, _ := json.Marshal(m)
		b.Write(rest)
	}
	return b.String()
}

func resultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &parts) // another form shows as nothing
	for _, p := range parts {
		s += p.Text
	}
	return s
}

func firstLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= n+1 {
		return s
	}
	return strings.Join(lines[:n], "\n") + fmt.Sprintf("\n… %d more lines", len(lines)-n)
}

// printable takes out everything that tells a terminal something, or that
// makes text look like other text.
func printable(s string) string {
	return strings.Map(func(c rune) rune {
		switch {
		case c == '\n' || c == '\t':
			return c
		case unicode.IsControl(c), unicode.Is(unicode.Bidi_Control, c), c == '\u2028', c == '\u2029':
			return -1
		}
		return c
	}, strings.ToValidUTF8(s, "\uFFFD"))
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(printable(s)), " ")
}
